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
	"slices"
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
func (p *player) artwork(dir string, s session, prov media.Provider) localImages {
	return localImages{browseAPI{Provider: prov, cache: p.discovery, scope: s.Scope}, dir}
}

type mediaSource interface {
	OpenPart(context.Context, media.Server, string, string, string, string) (*http.Response, error)
	OpenImage(context.Context, media.Server, string, string) (*http.Response, error)
	OpenSubtitle(context.Context, media.Server, string, string) (*http.Response, error)
	PlaybackDetails(context.Context, media.Server, string) (media.PlaybackDetails, error)
	Timeline(context.Context, media.Server, string, string, int64, int64) error
}

type cachedRedirect struct {
	location string
	status   int
	expires  time.Time
}

type playbackSession struct {
	server        media.Server
	api           mediaSource
	part, key     string
	duration      int64
	scope         string
	mu            sync.Mutex
	base          progress.Snapshot
	lastSeq       int64
	lastState     string
	lastCatalogAt time.Time
	stopped       bool
	stopStatus    string
	syncing       bool
	started       bool
	subtitles     []media.Subtitle
	cancel        context.CancelFunc
	ctx           context.Context
	expires       time.Time
	redirMu       sync.Mutex
	redirects     map[string]cachedRedirect
}

func redirectCacheTTL(cc string) time.Duration {
	const (
		minBurstTTL = 15 * time.Second
		defaultTTL  = 2 * time.Minute
	)
	lower := strings.ToLower(cc)
	if strings.Contains(lower, "no-store") || strings.Contains(lower, "no-cache") {
		return minBurstTTL
	}
	for _, part := range strings.Split(lower, ",") {
		part = strings.TrimSpace(part)
		if val, ok := strings.CutPrefix(part, "max-age="); ok {
			if secs, err := strconv.Atoi(strings.Trim(val, `"`)); err == nil {
				d := time.Duration(secs) * time.Second
				if d < minBurstTTL {
					return minBurstTTL
				}
				if d < defaultTTL {
					return d
				}
			}
		}
	}
	return defaultTTL
}

func (ps *playbackSession) lookupRedirect(method, ua string) (string, int, bool) {
	ps.redirMu.Lock()
	defer ps.redirMu.Unlock()
	if ps.redirects == nil {
		return "", 0, false
	}
	k := method + "\x00" + ua
	entry, ok := ps.redirects[k]
	if !ok {
		return "", 0, false
	}
	if time.Now().After(entry.expires) {
		delete(ps.redirects, k)
		return "", 0, false
	}
	return entry.location, entry.status, true
}

func (ps *playbackSession) storeRedirect(method, ua, location string, status int, ttl time.Duration) {
	ps.redirMu.Lock()
	defer ps.redirMu.Unlock()
	if ps.redirects == nil {
		ps.redirects = make(map[string]cachedRedirect, 2)
	}
	if len(ps.redirects) >= 8 {
		clear(ps.redirects)
	}
	ps.redirects[method+"\x00"+ua] = cachedRedirect{
		location: location,
		status:   status,
		expires:  time.Now().Add(ttl),
	}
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
	posters         *posters.Cache
	prio            *priorityGate
	preload         atomic.Bool
	paused          atomic.Bool
	posterWake      chan struct{}
	discovery       *discovery
	imageSlots      chan struct{}
	logoSlots       chan struct{}
	bgSlots         chan struct{}
	posterSaveSlots chan struct{}
	locks           itemLocks
	retired         map[string]*playbackSession
	db              *store.Store
	order           list.List
	images          map[string]imageSession

	logoMu      sync.Mutex
	logoFlights map[string]*logoFlight

	imageCtx    context.Context
	imageCancel context.CancelFunc
	bgWrites    sync.WaitGroup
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
		posters:         posters.New(dir),
		posterWake:      make(chan struct{}, 1),
		imageSlots:      make(chan struct{}, 10),
		logoSlots:       make(chan struct{}, 4),
		bgSlots:         make(chan struct{}, 1),
		posterSaveSlots: make(chan struct{}, 2),
		db:              db,
		listener:        l,
		capped:          capped,
		sessions:        map[string]*playbackSession{},
		images:          map[string]imageSession{},
		logoFlights:     map[string]*logoFlight{},
		imageCtx:        imageCtx,
		imageCancel:     imageCancel,
	}
	p.preload.Store(os.Getenv("CINEBRIDGE_PREFETCH_POSTERS") == "1")
	p.server = &http.Server{Handler: http.HandlerFunc(p.serveHTTP), IdleTimeout: 4 * time.Second, ReadHeaderTimeout: 5 * time.Second}
	go p.server.Serve(capped)
	return p, nil
}
func (p *player) clear() {
	p.mu.Lock()
	p.retired = nil
	for id, s := range p.sessions {
		s.cancel()
		delete(p.sessions, id)
	}
	prio := p.prio
	p.mu.Unlock()
	if prio != nil {
		prio.setPlaying(false)
	}
}
func (p *player) clearImages() {
	p.mu.Lock()
	p.imageCancel()
	p.mu.Unlock()
	p.bgWrites.Wait()
	p.mu.Lock()
	defer p.mu.Unlock()
	p.imageCtx, p.imageCancel = context.WithCancel(context.Background())
	p.order.Init()
	p.images = map[string]imageSession{}
}

func cloneCleanCreditSlice(src []media.Person) []media.Person {
	if len(src) == 0 {
		return nil
	}
	out := slices.Clone(src)
	for i := range out {
		if strings.HasPrefix(out[i].Thumb, "http://127.0.0.1:") {
			out[i].Thumb = ""
		}
	}
	return out
}

func (p *player) saveCreditsAsync(scope, serverID string, it media.Item) {
	if p.db == nil || scope == "" || serverID == "" || it.RatingKey == "" {
		return
	}
	// Detach credit slices synchronously so concurrent foreground decoratePage()
	// mutations can never race with SaveCredits or persist loopback image URLs.
	it.Role = cloneCleanCreditSlice(it.Role)
	it.GuestStar = cloneCleanCreditSlice(it.GuestStar)
	it.Director = cloneCleanCreditSlice(it.Director)
	it.Writer = cloneCleanCreditSlice(it.Writer)
	it.Producer = cloneCleanCreditSlice(it.Producer)
	p.mu.Lock()
	bgCtx := p.imageCtx
	if bgCtx.Err() != nil {
		p.mu.Unlock()
		return
	}
	p.bgWrites.Add(1)
	p.mu.Unlock()
	go func(row media.Item) {
		defer p.bgWrites.Done()
		if err := p.waitBackground(bgCtx); err != nil {
			return
		}
		select {
		case p.bgSlots <- struct{}{}:
			defer func() { <-p.bgSlots }()
		case <-bgCtx.Done():
			return
		}
		if err := p.waitBackground(bgCtx); err != nil {
			return
		}
		c, stop := context.WithTimeout(bgCtx, 15*time.Second)
		defer stop()
		_ = p.db.SaveCredits(c, scope, serverID, []media.Item{row})
	}(it)
}

func (p *player) savePosterAsync(scope, serverID, id string, raw []byte) {
	if p.posters == nil || !p.preload.Load() || p.hasActivePlayback() || scope == "" || serverID == "" || id == "" || len(raw) == 0 {
		return
	}
	select {
	case p.posterSaveSlots <- struct{}{}:
	default:
		return
	}
	p.mu.Lock()
	if p.imageCtx.Err() != nil {
		p.mu.Unlock()
		<-p.posterSaveSlots
		return
	}
	p.bgWrites.Add(1)
	p.mu.Unlock()
	buf := append([]byte(nil), raw...)
	go func() {
		defer func() {
			<-p.posterSaveSlots
			p.bgWrites.Done()
		}()
		_, _ = p.posters.SavePoster(scope, serverID, id, buf)
	}()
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

func (p *player) hasActivePoster(scope, server, id string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	img, ok := p.images[id]
	return ok && img.scope == scope && img.server.ClientIdentifier == server && img.kind == media.ImagePoster && !time.Now().After(img.expires)
}

// decoratePage proxies all artwork paths on a page using a single batched
// ClearLogo lookup, a single mutex lock, and per-page URL memoization.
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
			} else if (it.Type == "movie" || it.Type == "show") && it.RatingKey != "" {
				parentKeys = append(parentKeys, it.RatingKey)
			}
		}
	}
	var logos map[string]string
	if len(parentKeys) > 0 && p.db != nil {
		logos, _ = p.db.ClearLogos(ctx, scope, s.ClientIdentifier, parentKeys)
	}
	if api == nil || scope == "" || s.ClientIdentifier == "" {
		return
	}
	mac := hmac.New(sha256.New, []byte(scope))
	prefix := s.ClientIdentifier + "\x00"
	idFor := func(path string) string {
		if path == "" || strings.HasPrefix(path, "http://127.0.0.1:") || !api.ValidImagePath(path) {
			return ""
		}
		mac.Reset()
		mac.Write([]byte(prefix))
		mac.Write([]byte(path))
		var sum [32]byte
		return fmt.Sprintf("%x", mac.Sum(sum[:0])[:16])
	}

	now := time.Now()
	exp := now.Add(24 * time.Hour)
	baseURL := "http://" + p.listener.Addr().String() + "/image/"
	type memoKey struct {
		path string
		kind media.ImageKind
	}
	memo := make(map[memoKey]string, 64)

	p.mu.Lock()
	imgCtx := p.imageCtx
	touchImageLocked := func(id, path string, kind media.ImageKind) {
		if img, ok := p.images[id]; ok && now.After(img.expires) {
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
		p.images[id] = imageSession{scope: scope, node: node, server: s, api: api, path: path, kind: kind, expires: exp, ctx: imgCtx}
	}

	registerLocked := func(path string, kind media.ImageKind) string {
		if path == "" {
			return ""
		}
		if strings.HasPrefix(path, "http://127.0.0.1:") {
			return path
		}
		mk := memoKey{path: path, kind: kind}
		if cached, ok := memo[mk]; ok {
			return cached
		}
		if kind == media.ImageLogo && strings.HasPrefix(path, "/") && (strings.HasSuffix(path, ".png") || strings.HasSuffix(path, ".webp") || strings.HasSuffix(path, ".jpg")) {
			if p.posters != nil && p.posters.HasLogoFile(path) {
				memo[mk] = path
				return path
			}
		}
		if kind == media.ImagePoster && strings.HasPrefix(path, "/") && strings.HasSuffix(path, ".jpg") {
			if p.posters != nil && p.posters.HasPosterFile(path) {
				memo[mk] = path
				return path
			}
		}
		id := idFor(path)
		if id == "" {
			memo[mk] = ""
			return ""
		}
		if kind == media.ImageLogo {
			if local := p.posters.LogoFile(scope, s.ClientIdentifier, id); local != "" {
				memo[mk] = local
				return local
			}
		} else if kind == media.ImagePoster {
			if local := p.posters.PosterFile(scope, s.ClientIdentifier, id); local != "" {
				touchImageLocked(id, path, kind)
				memo[mk] = local
				return local
			}
		}
		touchImageLocked(id, path, kind)
		u := baseURL + id
		memo[mk] = u
		return u
	}

	for i := range page.Items {
		item := &page.Items[i]
		if item.ClearLogo == "" && len(logos) > 0 {
			parentKey := ""
			if item.Type == "episode" {
				parentKey = item.GrandparentRatingKey
			} else if item.Type == "season" {
				parentKey = item.ParentRatingKey
			} else if item.Type == "movie" || item.Type == "show" {
				parentKey = item.RatingKey
			}
			if parentKey != "" {
				item.ClearLogo = logos[parentKey]
			}
		}
		thumbKind := media.ImagePoster
		if item.Type == "episode" || item.Type == "season" {
			thumbKind = media.ImageOther
		}
		parentThumbKind := media.ImagePoster
		if item.Type == "episode" {
			parentThumbKind = media.ImageOther
		}
		item.Thumb = registerLocked(item.Thumb, thumbKind)
		item.ClearLogo = registerLocked(item.ClearLogo, media.ImageLogo)
		item.Art = registerLocked(item.Art, media.ImageBackdrop)
		item.ParentThumb = registerLocked(item.ParentThumb, parentThumbKind)
		item.GrandparentThumb = registerLocked(item.GrandparentThumb, media.ImagePoster)
		item.ParentArt = registerLocked(item.ParentArt, media.ImageBackdrop)
		item.GrandparentArt = registerLocked(item.GrandparentArt, media.ImageBackdrop)
		for _, group := range item.CreditGroups() {
			for j := range group {
				group[j].Thumb = registerLocked(group[j].Thumb, media.ImageCast)
			}
		}
	}
	for i := range page.People {
		page.People[i].Thumb = registerLocked(page.People[i].Thumb, media.ImageCast)
	}
	p.mu.Unlock()
}
func (p *player) close() { p.clear(); p.clearImages(); p.server.Close() }

const pendingSessionTTL = 90 * time.Second

func (p *player) add(parent context.Context, api mediaSource, s media.Server, part, key, scope string, details media.PlaybackDetails, subtitles []media.Subtitle) (string, string, error) {
	return p.addWithBase(parent, api, s, part, key, scope, details, progress.Snapshot{Offset: details.ViewOffset, Count: details.ViewCount, LastViewed: details.LastViewedAt}, subtitles)
}
func (p *player) addWithBase(parent context.Context, api mediaSource, s media.Server, part, key, scope string, details media.PlaybackDetails, base progress.Snapshot, subtitles []media.Subtitle) (string, string, error) {
	id, err := randomID()
	if err != nil {
		return "", "", err
	}
	ctx, cancel := context.WithCancel(parent)
	p.mu.Lock()
	now := time.Now()
	for old, ps := range p.retired {
		if now.After(ps.expires) {
			delete(p.retired, old)
		}
	}
	// Retire expired or unstarted pending sessions immediately; keep any actively
	// streaming session alive until the new session actually begins streaming so an
	// aborted play_prepare never kills ongoing playback.
	for old, ps := range p.sessions {
		if now.After(ps.expires) {
			ps.cancel()
			delete(p.sessions, old)
			continue
		}
		if !ps.started {
			ps.cancel()
			delete(p.sessions, old)
			if p.retired == nil {
				p.retired = make(map[string]*playbackSession)
			}
			ps.expires = now.Add(2 * time.Minute)
			p.retired[old] = ps
		}
	}
	p.sessions[id] = &playbackSession{server: s, api: api, part: part, key: key, duration: details.Duration, subtitles: subtitles, scope: scope, base: base, cancel: cancel, ctx: ctx, expires: now.Add(pendingSessionTTL)}
	p.mu.Unlock()
	return id, "http://" + p.listener.Addr().String() + "/play/" + id + media.Extension(part), nil
}

func (p *player) hasActivePlaybackLocked(now time.Time) bool {
	for id, ps := range p.sessions {
		if now.After(ps.expires) {
			ps.cancel()
			delete(p.sessions, id)
			continue
		}
		if ps.started {
			return true
		}
	}
	return false
}

func (p *player) hasActivePlayback() bool {
	p.mu.Lock()
	active := p.hasActivePlaybackLocked(time.Now())
	prio := p.prio
	p.mu.Unlock()
	if prio != nil {
		prio.setPlaying(active)
	}
	return active
}

func (p *player) waitBackground(ctx context.Context) error {
	if p.prio == nil {
		return ctx.Err()
	}
	return p.prio.waitBackground(ctx)
}

// activate promotes a prepared session to active playback and revokes any prior
// active streams while keeping them as short-lived event targets for late stops.
func (p *player) activate(id string) {
	p.mu.Lock()
	cur := p.sessions[id]
	if cur == nil {
		p.mu.Unlock()
		return
	}
	now := time.Now()
	cur.started = true
	cur.expires = now.Add(12 * time.Hour)
	for old, ps := range p.sessions {
		if old == id {
			continue
		}
		ps.cancel()
		delete(p.sessions, old)
		if p.retired == nil {
			p.retired = make(map[string]*playbackSession)
		}
		ps.expires = now.Add(2 * time.Minute)
		p.retired[old] = ps
	}
	prio := p.prio
	p.mu.Unlock()
	if prio != nil {
		prio.setPlaying(true)
	}
}

func (p *player) abortPrepared(id, scope, server string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	ps := p.sessions[id]
	if ps == nil || ps.started || ps.scope != scope || ps.server.ClientIdentifier != server {
		return false
	}
	ps.cancel()
	delete(p.sessions, id)
	return true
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
func (p *player) retireStopped(id string) {
	p.mu.Lock()
	now := time.Now()
	if ps := p.sessions[id]; ps != nil {
		ps.cancel()
		delete(p.sessions, id)
		if p.retired == nil {
			p.retired = make(map[string]*playbackSession)
		}
		ps.expires = now.Add(2 * time.Minute)
		p.retired[id] = ps
	} else if ps := p.retired[id]; ps != nil {
		ps.expires = now.Add(2 * time.Minute)
	}
	active := p.hasActivePlaybackLocked(now)
	prio := p.prio
	p.mu.Unlock()
	if prio != nil {
		prio.setPlaying(active)
	}
}
func (p *player) end(id string) {
	p.mu.Lock()
	if ps := p.sessions[id]; ps != nil {
		ps.cancel()
		delete(p.sessions, id)
	}
	delete(p.retired, id)
	active := p.hasActivePlaybackLocked(time.Now())
	prio := p.prio
	p.mu.Unlock()
	if prio != nil {
		prio.setPlaying(active)
	}
}

func (p *player) waitProgressSync() {
	p.bgWrites.Wait()
}

func (p *player) enqueueProgressSync(id string, ps *playbackSession) {
	if p.db == nil || ps == nil {
		return
	}
	p.mu.Lock()
	bgCtx := p.imageCtx
	if bgCtx.Err() != nil {
		p.mu.Unlock()
		ps.mu.Lock()
		ps.syncing = false
		ps.mu.Unlock()
		return
	}
	p.bgWrites.Add(1)
	p.mu.Unlock()

	go func() {
		defer p.bgWrites.Done()
		var syncedSeq int64
		for {
			if bgCtx.Err() != nil {
				ps.mu.Lock()
				ps.syncing = false
				ps.mu.Unlock()
				return
			}
			release, err := p.locks.acquire(bgCtx, mediaKey{ps.scope, ps.server.ClientIdentifier, ps.key})
			if err != nil {
				ps.mu.Lock()
				ps.syncing = false
				ps.mu.Unlock()
				return
			}
			ps.mu.Lock()
			seenSeq := ps.lastSeq
			ps.mu.Unlock()
			pending, err := p.db.Pending(bgCtx, id)
			if errors.Is(err, store.ErrMissing) {
				release()
				ps.mu.Lock()
				// Exit whenever no newer play_event arrived while Pending() ran;
				// prevents busy-spinning if a newer session superseded this outbox row.
				if ps.lastSeq <= seenSeq {
					ps.syncing = false
					ps.mu.Unlock()
					return
				}
				ps.mu.Unlock()
				continue
			}
			if err != nil || pending.Conflict {
				release()
				ps.mu.Lock()
				if pending.Conflict && ps.stopped {
					ps.stopStatus = "conflict"
				}
				ps.syncing = false
				ps.mu.Unlock()
				return
			}

			remoteCtx, remoteCancel := context.WithTimeout(bgCtx, 25*time.Second)
			remote, rerr := ps.api.PlaybackDetails(remoteCtx, ps.server, ps.key)
			if rerr != nil {
				remoteCancel()
				release()
				ps.mu.Lock()
				ps.syncing = false
				ps.mu.Unlock()
				return
			}
			observed := progress.Snapshot{Offset: remote.ViewOffset, Count: remote.ViewCount, LastViewed: remote.LastViewedAt}
			if !observed.Equal(pending.Base) {
				remoteCancel()
				if pending.Attempted && pending.MatchesOutcome(observed) {
					finCtx, finCancel := context.WithTimeout(context.Background(), 15*time.Second)
					applyCat := observed != (progress.Snapshot{}) || pending.Offset == 0
					acked, ackErr := p.db.AckOrAdvanceWatchState(finCtx, id, pending.Seq, observed, ps.scope, ps.server.ClientIdentifier, ps.key, applyCat)
					finCancel()
					syncedSeq = pending.Seq
					release()
					ps.mu.Lock()
					ps.base = observed
					if ackErr == nil && acked && applyCat {
						ps.lastCatalogAt = time.Now()
					}
					if ackErr != nil || (acked && ps.lastSeq <= syncedSeq) {
						ps.syncing = false
						ps.mu.Unlock()
						return
					}
					ps.mu.Unlock()
					continue
				}
				finCtx, finCancel := context.WithTimeout(context.Background(), 15*time.Second)
				_ = p.db.Conflict(finCtx, id)
				finCancel()
				release()
				ps.mu.Lock()
				if ps.stopped {
					ps.stopStatus = "conflict"
				}
				ps.syncing = false
				ps.mu.Unlock()
				return
			}
			markCtx, markCancel := context.WithTimeout(context.Background(), 15*time.Second)
			_ = p.db.MarkAttempted(markCtx, id, pending.Seq)
			markCancel()
			if terr := ps.api.Timeline(remoteCtx, ps.server, ps.key, pending.State, pending.Offset, pending.Duration); terr != nil {
				canceled := remoteCtx.Err() != nil
				remoteCancel()
				if !canceled {
					finCtx, finCancel := context.WithTimeout(context.Background(), 15*time.Second)
					_ = p.db.Conflict(finCtx, id)
					finCancel()
				}
				release()
				ps.mu.Lock()
				if !canceled && ps.stopped {
					ps.stopStatus = "conflict"
				}
				ps.syncing = false
				ps.mu.Unlock()
				return
			}
			remote, rerr = ps.api.PlaybackDetails(remoteCtx, ps.server, ps.key)
			canceled := remoteCtx.Err() != nil
			remoteCancel()
			if rerr != nil {
				if !canceled {
					finCtx, finCancel := context.WithTimeout(context.Background(), 15*time.Second)
					_ = p.db.Conflict(finCtx, id)
					finCancel()
				}
				release()
				ps.mu.Lock()
				if !canceled && ps.stopped {
					ps.stopStatus = "conflict"
				}
				ps.syncing = false
				ps.mu.Unlock()
				return
			}

			newBase := progress.Snapshot{Offset: remote.ViewOffset, Count: remote.ViewCount, LastViewed: remote.LastViewedAt}
			finCtx, finCancel := context.WithTimeout(context.Background(), 15*time.Second)
			applyCat := newBase != (progress.Snapshot{}) || pending.Offset == 0
			acked, ackErr := p.db.AckOrAdvanceWatchState(finCtx, id, pending.Seq, newBase, ps.scope, ps.server.ClientIdentifier, ps.key, applyCat)
			finCancel()
			syncedSeq = pending.Seq
			release()

			ps.mu.Lock()
			ps.base = newBase
			if ackErr == nil && acked && applyCat {
				ps.lastCatalogAt = time.Now()
			}
			if ackErr != nil || (acked && ps.lastSeq <= syncedSeq) {
				ps.syncing = false
				ps.mu.Unlock()
				return
			}
			ps.mu.Unlock()
		}
	}()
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
			if diskPath := p.posters.LogoFile(image.scope, image.server.ClientIdentifier, id); diskPath != "" {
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
			if diskPath := p.posters.PosterFile(image.scope, image.server.ClientIdentifier, id); diskPath != "" {
				if file, err := os.Open(diskPath); err == nil {
					defer file.Close()
					if info, e := file.Stat(); e == nil && info.Mode().IsRegular() && info.Size() > 0 {
						w.Header().Set("Content-Type", "image/jpeg")
						w.Header().Set("Cache-Control", "private, max-age=3600")
						http.ServeContent(w, r, "poster.jpg", info.ModTime(), file)
						return
					}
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
		if image.kind == media.ImagePoster && r.Method == "GET" && res.StatusCode == 200 && p.preload.Load() {
			const maxPoster = 6 << 20
			data, readErr := io.ReadAll(io.LimitReader(res.Body, maxPoster+1))
			if readErr != nil {
				http.Error(w, "image unavailable", 502)
				return
			}
			for _, key := range []string{"Content-Type", "ETag", "Last-Modified"} {
				if value := res.Header.Get(key); value != "" {
					w.Header().Set(key, value)
				}
			}
			w.Header().Set("Cache-Control", "private, max-age=3600")
			if len(data) > 0 && len(data) <= maxPoster {
				w.Header().Set("Content-Length", strconv.Itoa(len(data)))
				w.WriteHeader(200)
				_, _ = w.Write(data)
				p.savePosterAsync(image.scope, image.server.ClientIdentifier, id, data)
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
	p.activate(id)
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	defer context.AfterFunc(s.ctx, cancel)()
	ua := r.Header.Get("User-Agent")
	if loc, code, ok := s.lookupRedirect(r.Method, ua); ok {
		w.Header().Set("Location", loc)
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(code)
		return
	}
	res, err := s.api.OpenPart(ctx, s.server, s.part, r.Method, r.Header.Get("Range"), ua)
	if err != nil {
		if ctx.Err() == nil {
			logWarnf("open media stream failed (key=%s): %v", s.key, err)
		}
		http.Error(w, "media unavailable", 502)
		return
	}
	defer res.Body.Close()
	if loc := res.Header.Get("Location"); loc != "" && (res.StatusCode == http.StatusMovedPermanently ||
		res.StatusCode == http.StatusFound ||
		res.StatusCode == http.StatusSeeOther ||
		res.StatusCode == http.StatusTemporaryRedirect ||
		res.StatusCode == http.StatusPermanentRedirect) {
		// Never forward permanent 301/308 codes to Kodi for expiring signed CDN links;
		// preserve 307 when upstream sent 307/308, otherwise emit 302.
		outCode := http.StatusFound
		if res.StatusCode == http.StatusTemporaryRedirect || res.StatusCode == http.StatusPermanentRedirect {
			outCode = http.StatusTemporaryRedirect
		}
		s.storeRedirect(r.Method, ua, loc, outCode, redirectCacheTTL(res.Header.Get("Cache-Control")))
		w.Header().Set("Location", loc)
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(outCode)
		return
	}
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
	now := time.Now()
	for id, active := range p.sessions {
		if now.After(active.expires) {
			active.cancel()
			delete(p.sessions, id)
			continue
		}
		if active.started && active.scope == scope && active.server.ClientIdentifier == server && active.key == key {
			return true
		}
	}
	return false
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
	case "watch_mark", "rating_set":
		if len(request.Args) >= 2 {
			key = request.Args[1]
		}
	case "play_event":
		if len(request.Args) == 0 || p.eventTarget(request.Args[0]) == nil {
			return map[string]any{"status": "invalid"}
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
		if e = api.MarkWatched(ctx, srv, request.Args[1], request.Args[2] == "watched"); e != nil {
			return map[string]any{"status": statusFor(e)}
		}
		if p.db.ClearOutboxKey(ctx, s.Scope, s.LastServer, request.Args[1]) != nil {
			return map[string]any{"status": "storage_error"}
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
			} else if !errors.Is(e, store.ErrMissing) {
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
						p.saveCreditsAsync(s.Scope, s.LastServer, parent)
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
		remoteBase := progress.Snapshot{Offset: details.ViewOffset, Count: details.ViewCount, LastViewed: details.LastViewedAt}
		if p.db != nil && details.RatingKey != "" {
			if pending, pe := p.db.PendingForKey(ctx, s.Scope, s.LastServer, details.RatingKey); pe == nil {
				if pending.Conflict || remoteBase.Equal(pending.Base) {
					local := progress.LocalSnapshot(pending, pending.Base.LastViewed)
					details.ViewOffset = local.Offset
					details.ViewCount = local.Count
					if local.LastViewed > details.LastViewedAt {
						details.LastViewedAt = local.LastViewed
					}
					if version == "" && part != "" && details.ViewOffset > 0 {
						part = ""
					}
				}
			}
		}
		if part == "" {
			return map[string]any{"status": "play_details", "details": details}
		}
		id, endpoint, e := p.addWithBase(context.Background(), api, srv, part, details.RatingKey, s.Scope, details, remoteBase, subtitles)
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
	if request.Action == "play_abort" {
		if len(request.Args) != 1 || len(request.Args[0]) != 32 {
			return map[string]any{"status": "invalid"}
		}
		p.abortPrepared(request.Args[0], s.Scope, s.LastServer)
		return map[string]any{"status": "ok"}
	}
	if request.Action == "play_event" {
		if len(request.Args) != 4 {
			return map[string]any{"status": "invalid"}
		}
		id := request.Args[0]
		ps := p.eventTarget(id)
		if ps == nil || ps.scope != s.Scope || ps.server.ClientIdentifier != s.LastServer {
			return map[string]any{"status": "invalid"}
		}
		state := request.Args[1]
		offset, e1 := strconv.ParseInt(request.Args[2], 10, 64)
		seq, e2 := strconv.ParseInt(request.Args[3], 10, 64)
		if e1 != nil || e2 != nil || (state != "playing" && state != "paused" && state != "stopped") || offset < 0 || seq < 1 || ps.duration <= 0 {
			return map[string]any{"status": "invalid"}
		}
		offset = min(offset, ps.duration)

		ps.mu.Lock()
		if ps.stopped {
			status := "invalid"
			if state == "stopped" && seq == ps.lastSeq {
				status = ps.stopStatus
				if status == "" {
					status = "ok"
				}
			}
			ps.mu.Unlock()
			return map[string]any{"status": status}
		}
		if seq == ps.lastSeq {
			status := "invalid"
			if state == ps.lastState {
				status = "ok"
			}
			ps.mu.Unlock()
			return map[string]any{"status": status}
		}
		if seq < ps.lastSeq {
			ps.mu.Unlock()
			return map[string]any{"status": "invalid"}
		}

		// Commit locally to SQLite outbox (and atomically update catalogue items on
		// pause/stop or periodic 60s checkpoints) in a single transaction so slow
		// remote networks or USB SSD write bursts never leave half-committed state.
		now := time.Now()
		updateCatalog := state != "playing" || ps.lastCatalogAt.IsZero() || now.Sub(ps.lastCatalogAt) >= 60*time.Second
		writeCtx, writeCancel := context.WithTimeout(context.Background(), 15*time.Second)
		record := progress.Record{
			ID:       id,
			Scope:    ps.scope,
			Server:   ps.server.ClientIdentifier,
			Key:      ps.key,
			State:    state,
			Offset:   offset,
			Duration: ps.duration,
			Seq:      seq,
			Base:     ps.base,
		}
		pending, e := p.db.QueueAndUpdateWatchState(writeCtx, record, updateCatalog, now.Unix())
		writeCancel()
		if e != nil {
			ps.mu.Unlock()
			logWarnf("queue play_event failed (key=%s seq=%d): %v", ps.key, seq, e)
			return map[string]any{"status": "storage_error"}
		}
		if updateCatalog {
			ps.lastCatalogAt = now
		}

		ps.lastSeq = seq
		ps.lastState = state
		status := "ok"
		if pending.Conflict {
			status = "conflict"
		}
		if state == "stopped" {
			ps.stopped = true
			ps.stopStatus = status
			p.retireStopped(id)
		} else {
			p.activate(id)
		}
		shouldSpawn := false
		if !pending.Conflict && !ps.syncing {
			ps.syncing = true
			shouldSpawn = true
		}
		ps.mu.Unlock()

		if shouldSpawn {
			p.enqueueProgressSync(id, ps)
		}
		return map[string]any{"status": status}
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
