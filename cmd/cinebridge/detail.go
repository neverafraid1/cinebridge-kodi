package main

import (
	"context"
	"errors"
	"io"
	"sync"
	"sync/atomic"
	"time"

	"github.com/neverafraid1/cinebridge-kodi/internal/media"
	"github.com/neverafraid1/cinebridge-kodi/internal/store"
)

func (p *player) localLogoFile(scope string, api imageSource, s media.Server, path string) string {
	if api == nil || path == "" {
		return ""
	}
	id := imageIDFor(api, scope, s.ClientIdentifier, path)
	if id == "" {
		return ""
	}
	return p.posters.LogoFile(scope, s.ClientIdentifier, id)
}

// logoURL returns a verified local disk path when the logo is already cached
// (enabling synchronous Frame 0 rendering in Kodi) or a proxied loopback URL
// that populates the disk cache on first fetch.
func (p *player) logoURL(scope string, api imageSource, s media.Server, path string) string {
	if api == nil || path == "" {
		return ""
	}
	id := imageIDFor(api, scope, s.ClientIdentifier, path)
	if id == "" {
		return ""
	}
	if local := p.posters.LogoFile(scope, s.ClientIdentifier, id); local != "" {
		return local
	}
	return p.imageKind(scope, api, s, path, media.ImageLogo)
}

// warmLogo ensures a ClearLogo is cached locally with its image extension so
// Kodi can render it synchronously on Frame 0 without queueing behind posters.
// Concurrent requests for the same logo are deduplicated via per-ID singleflight.
func (p *player) warmLogo(ctx context.Context, scope string, api imageSource, srv media.Server, path string) string {
	if api == nil || path == "" {
		return ""
	}
	id := imageIDFor(api, scope, srv.ClientIdentifier, path)
	if id == "" {
		return ""
	}
	if local := p.posters.LogoFile(scope, srv.ClientIdentifier, id); local != "" {
		return local
	}
	flightKey := scope + "\x00" + srv.ClientIdentifier + "\x00" + id
	p.logoMu.Lock()
	if p.logoFlights == nil {
		p.logoFlights = map[string]*logoFlight{}
	}
	if f, ok := p.logoFlights[flightKey]; ok {
		p.logoMu.Unlock()
		select {
		case <-f.done:
			return f.path
		case <-ctx.Done():
			return ""
		}
	}
	f := &logoFlight{done: make(chan struct{})}
	p.logoFlights[flightKey] = f
	p.logoMu.Unlock()
	defer func() {
		p.logoMu.Lock()
		delete(p.logoFlights, flightKey)
		close(f.done)
		p.logoMu.Unlock()
	}()

	if local := p.posters.LogoFile(scope, srv.ClientIdentifier, id); local != "" {
		f.path = local
		return local
	}
	select {
	case p.logoSlots <- struct{}{}:
		defer func() { <-p.logoSlots }()
	case <-ctx.Done():
		return ""
	}
	res, err := api.OpenImage(ctx, srv, path, "GET")
	if err != nil {
		return ""
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return ""
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, (2<<20)+1))
	if err != nil || len(data) == 0 || len(data) > 2<<20 {
		return ""
	}
	saved, err := p.posters.SaveLogo(scope, srv.ClientIdentifier, id, data)
	if err != nil {
		return ""
	}
	f.path = saved
	return saved
}

func selectSeasonIndex(items []media.Item, focusKey, targetKey string) int {
	if len(items) == 0 {
		return 0
	}
	want := focusKey
	if want == "" {
		want = targetKey
	}
	if want != "" {
		for i, r := range items {
			if r.RatingKey == want {
				return i
			}
		}
	}
	firstUnwatched, firstRegular := -1, -1
	for i, r := range items {
		if r.Index != nil && *r.Index == 0 {
			continue
		}
		if firstRegular < 0 {
			firstRegular = i
		}
		viewed := 0
		if r.ViewedLeafCount != nil {
			viewed = int(*r.ViewedLeafCount)
		}
		total := 1
		if r.LeafCount != nil {
			total = int(*r.LeafCount)
		}
		if viewed > 0 && viewed < total {
			return i
		}
		if viewed < total && firstUnwatched < 0 {
			firstUnwatched = i
		}
	}
	if firstUnwatched >= 0 {
		return firstUnwatched
	}
	if firstRegular >= 0 {
		return firstRegular
	}
	return 0
}

func selectEpisodeIndex(items []media.Item, focusKey, targetKey string) int {
	if len(items) == 0 {
		return 0
	}
	want := focusKey
	if want == "" {
		want = targetKey
	}
	if want != "" {
		for i, r := range items {
			if r.RatingKey == want {
				return i
			}
		}
	}
	for i, r := range items {
		if r.ViewOffset > 0 {
			return i
		}
	}
	for i, r := range items {
		if r.ViewCount == 0 {
			return i
		}
	}
	return 0
}

type detailArgs struct {
	serverID      string
	kind          string
	key           string
	targetSeason  string
	targetEpisode string
}

func parseDetailArgs(s session, args []string) (detailArgs, string) {
	if len(args) < 3 || len(args) > 5 {
		return detailArgs{}, "invalid"
	}
	d := detailArgs{serverID: args[0], kind: args[1], key: args[2]}
	if d.serverID == "" || d.serverID != s.LastServer || !media.ValidKey(d.key) {
		return detailArgs{}, "invalid"
	}
	if d.kind != "movie" && d.kind != "show" && d.kind != "season" && d.kind != "episode" {
		return detailArgs{}, "invalid"
	}
	if len(args) >= 4 && args[3] != "" {
		if !media.ValidKey(args[3]) {
			return detailArgs{}, "invalid"
		}
		d.targetSeason = args[3]
	}
	if len(args) == 5 && args[4] != "" {
		if !media.ValidKey(args[4]) {
			return detailArgs{}, "invalid"
		}
		d.targetEpisode = args[4]
	}
	if s.Token == "" {
		return detailArgs{}, "login"
	}
	return d, ""
}

func detailErrorStatus(e error) string {
	if errors.Is(e, media.ErrUnauthorized) {
		return "reauth"
	}
	if errors.Is(e, media.ErrUnsupported) {
		return "unsupported"
	}
	return "unavailable"
}

func focusOrAuto(v string) string {
	if v != "" {
		return v
	}
	return "auto"
}

func (p *player) readLocalListPage(ctx context.Context, scope, serverID, listKind, listKey, focusKey string) (*media.Page, string) {
	if p.db == nil || scope == "" {
		return nil, "miss"
	}
	l := store.List{Scope: scope, Server: serverID, Kind: listKind, Key: listKey}
	sec, err := p.db.Section(ctx, l)
	if errors.Is(err, store.ErrMissing) {
		return nil, "miss"
	}
	if err != nil {
		return nil, "storage_error"
	}
	if err = p.db.CheckLocal(ctx, scope, serverID, sec, listKind); errors.Is(err, store.ErrMissing) {
		return nil, "miss"
	} else if err != nil {
		return nil, "storage_error"
	}
	q := media.Query{Kind: listKind, Key: listKey, Start: 0, Size: 30, FocusKey: focusKey}
	page, err := p.db.QueryPage(ctx, l, q)
	if errors.Is(err, store.ErrMissing) {
		return nil, "miss"
	}
	if err != nil {
		return nil, "storage_error"
	}
	return &page, ""
}

func (p *player) loadLocalCollectionAndRelated(ctx context.Context, scope, serverID, kind, key string, item media.Item) (*media.Page, string, *media.Page, string) {
	if p.db == nil || (kind != "movie" && kind != "show") {
		return nil, "", nil, ""
	}
	var relatedPage *media.Page
	if page, e := p.db.Related(ctx, scope, serverID, key, 16); e == nil && len(page.Items) > 0 {
		relatedPage = &page
	} else if e != nil && !errors.Is(e, store.ErrMissing) {
		return nil, "", nil, "storage_error"
	}
	var collectionTag string
	var collectionPage *media.Page
	for _, tag := range item.Collection {
		if tag.Tag == "" {
			continue
		}
		page, e := p.db.CollectionItems(ctx, scope, serverID, kind, tag.Tag, key, 20)
		if e == nil && len(page.Items) > 0 {
			collectionTag = tag.Tag
			collectionPage = &page
			break
		}
		if e != nil && !errors.Is(e, store.ErrMissing) {
			return nil, "", nil, "storage_error"
		}
	}
	return relatedPage, collectionTag, collectionPage, ""
}

type onlineEnrichParams struct {
	scope           string
	serverID        string
	kind            string
	key             string
	playKey         string
	rawLogo         string
	needFullCredits bool
	wantRelated     bool
	logoWait        time.Duration
	resolveOnline   func(context.Context) (media.Provider, media.Server, error)
	artAPI          imageSource
	localSrv        media.Server
}

type onlineEnrichResult struct {
	unauth      bool
	versions    []media.Version
	markers     []media.Marker
	extras      []media.Extra
	fullItem    *media.Item
	relatedPage *media.Page
	warmedLogo  string
	rawLogo     string
}

func (p *player) runOnlineEnrich(ctx context.Context, cfg onlineEnrichParams) onlineEnrichResult {
	var (
		wg       sync.WaitGroup
		mu       sync.Mutex
		unauth   atomic.Bool
		res      onlineEnrichResult
	)
	setLogo := func(raw, warmed string) {
		mu.Lock()
		if res.rawLogo == "" && raw != "" {
			res.rawLogo = raw
		}
		if res.warmedLogo == "" && warmed != "" {
			res.warmedLogo = warmed
		}
		mu.Unlock()
	}
	warmLogo := func(parent context.Context, api imageSource, srv media.Server, logoPath string) {
		if logoPath == "" {
			return
		}
		wc := parent
		var cancel context.CancelFunc
		if cfg.logoWait > 0 {
			wc, cancel = context.WithTimeout(parent, cfg.logoWait)
			defer cancel()
		}
		warmed := p.warmLogo(wc, cfg.scope, api, srv, logoPath)
		setLogo(logoPath, warmed)
	}

	combinedMovie := cfg.needFullCredits && cfg.playKey != "" && cfg.playKey == cfg.key
	if combinedMovie {
		wg.Add(1)
		go func() {
			defer wg.Done()
			api, srv, e := cfg.resolveOnline(ctx)
			if e != nil {
				if errors.Is(e, media.ErrUnauthorized) {
					unauth.Store(true)
				}
				return
			}
			if fp, ok := api.(media.FullPlaybackSource); ok {
				full, d, e := fp.FullPlaybackDetails(ctx, srv, cfg.key)
				if e != nil {
					if errors.Is(e, media.ErrUnauthorized) {
						unauth.Store(true)
					}
					return
				}
				mu.Lock()
				res.fullItem = &full
				res.versions = d.Versions
				res.markers = d.Markers
				res.extras = d.Extras
				mu.Unlock()
				p.saveCreditsAsync(cfg.scope, cfg.serverID, full)
				logo := cfg.rawLogo
				if logo == "" {
					logo = full.ClearLogo
				}
				if logo == "" {
					logo = d.ClearLogo
				}
				if logo != "" {
					warmLogo(ctx, api, srv, logo)
				}
				return
			}
			var sub sync.WaitGroup
			sub.Add(2)
			go func() {
				defer sub.Done()
				full, e := api.ItemDetails(ctx, srv, cfg.key)
				if e != nil {
					if errors.Is(e, media.ErrUnauthorized) {
						unauth.Store(true)
					}
					return
				}
				mu.Lock()
				res.fullItem = &full
				mu.Unlock()
				p.saveCreditsAsync(cfg.scope, cfg.serverID, full)
				if cfg.rawLogo == "" && full.ClearLogo != "" {
					warmLogo(ctx, api, srv, full.ClearLogo)
				}
			}()
			go func() {
				defer sub.Done()
				d, e := api.PlaybackDetails(ctx, srv, cfg.playKey)
				if e != nil {
					if errors.Is(e, media.ErrUnauthorized) {
						unauth.Store(true)
					}
					return
				}
				mu.Lock()
				res.versions = d.Versions
				res.markers = d.Markers
				res.extras = d.Extras
				mu.Unlock()
				if cfg.rawLogo == "" && d.ClearLogo != "" {
					warmLogo(ctx, api, srv, d.ClearLogo)
				}
			}()
			sub.Wait()
		}()
	} else {
		if cfg.needFullCredits {
			wg.Add(1)
			go func() {
				defer wg.Done()
				api, srv, e := cfg.resolveOnline(ctx)
				if e != nil {
					if errors.Is(e, media.ErrUnauthorized) {
						unauth.Store(true)
					}
					return
				}
				full, e := api.ItemDetails(ctx, srv, cfg.key)
				if e != nil {
					if errors.Is(e, media.ErrUnauthorized) {
						unauth.Store(true)
					}
					return
				}
				mu.Lock()
				res.fullItem = &full
				mu.Unlock()
				p.saveCreditsAsync(cfg.scope, cfg.serverID, full)
				if cfg.rawLogo == "" && full.ClearLogo != "" {
					warmLogo(ctx, api, srv, full.ClearLogo)
				}
			}()
		}
		if cfg.playKey != "" {
			wg.Add(1)
			go func() {
				defer wg.Done()
				api, srv, e := cfg.resolveOnline(ctx)
				if e != nil {
					if errors.Is(e, media.ErrUnauthorized) {
						unauth.Store(true)
					}
					return
				}
				d, e := api.PlaybackDetails(ctx, srv, cfg.playKey)
				if e != nil {
					if errors.Is(e, media.ErrUnauthorized) {
						unauth.Store(true)
					}
					return
				}
				mu.Lock()
				res.versions = d.Versions
				res.markers = d.Markers
				res.extras = d.Extras
				mu.Unlock()
				if cfg.rawLogo == "" && cfg.kind != "season" {
					logo := d.ClearLogo
					if logo == "" && !cfg.needFullCredits && d.Type == "episode" && d.GrandparentRatingKey != "" {
						if parent, err := api.ItemDetails(ctx, srv, d.GrandparentRatingKey); err == nil {
							logo = parent.ClearLogo
							p.saveCreditsAsync(cfg.scope, cfg.serverID, parent)
						}
					}
					if logo != "" {
						warmLogo(ctx, api, srv, logo)
					}
				}
			}()
		}
	}

	if cfg.rawLogo != "" && !combinedMovie && p.localLogoFile(cfg.scope, cfg.artAPI, cfg.localSrv, cfg.rawLogo) == "" {
		wg.Add(1)
		go func() {
			defer wg.Done()
			warmLogo(ctx, cfg.artAPI, cfg.localSrv, cfg.rawLogo)
		}()
	}

	if cfg.wantRelated && (cfg.kind == "movie" || cfg.kind == "show") {
		wg.Add(1)
		go func() {
			defer wg.Done()
			api, srv, e := cfg.resolveOnline(ctx)
			if e != nil {
				return
			}
			if page, e := api.Related(ctx, srv, cfg.key, 16); e == nil && len(page.Items) > 0 {
				mu.Lock()
				res.relatedPage = &page
				mu.Unlock()
			}
		}()
	}

	wg.Wait()
	res.unauth = unauth.Load()
	return res
}

// detailBundle resolves an entire Detail screen in one parallel round-trip
// (used as fallback when an item is not yet synced locally).
func (p *player) detailBundle(ctx context.Context, dir string, s session, args []string) any {
	d, errStatus := parseDetailArgs(s, args)
	if errStatus != "" {
		return map[string]any{"status": errStatus}
	}
	prov, err := openProvider(s)
	if err != nil {
		return map[string]any{"status": "corrupt_session"}
	}
	bapi := browseAPI{Provider: prov, cache: p.discovery, scope: s.Scope}
	artAPI := p.artwork(dir, s, prov)
	localSrv := media.Server{Provider: s.providerKind(), ClientIdentifier: d.serverID}

	var (
		onlineOnce sync.Once
		onlineAPI  media.Provider
		onlineSrv  media.Server
		onlineErr  error
	)
	resolveOnline := func(c context.Context) (media.Provider, media.Server, error) {
		onlineOnce.Do(func() {
			onlineAPI, onlineSrv, onlineErr = p.selectedServer(c, s, d.serverID)
		})
		return onlineAPI, onlineSrv, onlineErr
	}

	var (
		item         media.Item
		hasItem      bool
		seasonsPage  *media.Page
		seasonIdx    int
		episodesPage *media.Page
		episodeIdx   int
		playKey      string
		rawLogo      string
	)
	if d.kind != "season" {
		if p.db != nil {
			if it, e := p.db.Item(ctx, s.Scope, d.serverID, d.key); e == nil {
				item = it
				hasItem = true
			} else if !errors.Is(e, store.ErrMissing) {
				return map[string]any{"status": "storage_error"}
			}
		}
		if !hasItem {
			api, srv, e := resolveOnline(ctx)
			if e != nil {
				return map[string]any{"status": detailErrorStatus(e)}
			}
			it, e := api.ItemDetails(ctx, srv, d.key)
			if e != nil {
				return map[string]any{"status": detailErrorStatus(e)}
			}
			item = it
			hasItem = true
		}
		rawLogo = item.ClearLogo
	}

	if d.kind == "show" {
		sv := openPageWithStore(ctx, bapi, s, d.serverID, media.Query{
			Kind: "season", Key: d.key, Start: 0, Size: 30, FocusKey: focusOrAuto(d.targetSeason),
		}, p.db)
		if sv.Status != "page" || sv.Page == nil {
			return sv
		}
		seasonsPage = sv.Page
		seasonIdx = selectSeasonIndex(seasonsPage.Items, seasonsPage.FocusKey, d.targetSeason)
		if len(seasonsPage.Items) > 0 {
			seasonKey := seasonsPage.Items[seasonIdx].RatingKey
			ev := openPageWithStore(ctx, bapi, s, d.serverID, media.Query{
				Kind: "episode", Key: seasonKey, Start: 0, Size: 30, FocusKey: focusOrAuto(d.targetEpisode),
			}, p.db)
			if ev.Status != "page" || ev.Page == nil {
				return ev
			}
			episodesPage = ev.Page
			if p.db != nil {
				if e := p.db.AttachCredits(ctx, s.Scope, d.serverID, episodesPage.Items); e != nil {
					return map[string]any{"status": "storage_error"}
				}
			}
			episodeIdx = selectEpisodeIndex(episodesPage.Items, episodesPage.FocusKey, d.targetEpisode)
			if len(episodesPage.Items) > 0 {
				playKey = episodesPage.Items[episodeIdx].RatingKey
			}
		}
	} else if d.kind == "season" {
		ev := openPageWithStore(ctx, bapi, s, d.serverID, media.Query{
			Kind: "episode", Key: d.key, Start: 0, Size: 30, FocusKey: focusOrAuto(d.targetEpisode),
		}, p.db)
		if ev.Status != "page" || ev.Page == nil {
			return ev
		}
		episodesPage = ev.Page
		if p.db != nil {
			if e := p.db.AttachCredits(ctx, s.Scope, d.serverID, episodesPage.Items); e != nil {
				return map[string]any{"status": "storage_error"}
			}
		}
		episodeIdx = selectEpisodeIndex(episodesPage.Items, episodesPage.FocusKey, d.targetEpisode)
		if len(episodesPage.Items) > 0 {
			playKey = episodesPage.Items[episodeIdx].RatingKey
		}
	} else {
		playKey = item.RatingKey
	}

	relatedPage, collectionTag, collectionPage, dbStatus := p.loadLocalCollectionAndRelated(ctx, s.Scope, d.serverID, d.kind, d.key, item)
	if dbStatus != "" {
		return map[string]any{"status": dbStatus}
	}

	enrichCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	en := p.runOnlineEnrich(enrichCtx, onlineEnrichParams{
		scope:           s.Scope,
		serverID:        d.serverID,
		kind:            d.kind,
		key:             d.key,
		playKey:         playKey,
		rawLogo:         rawLogo,
		needFullCredits: hasItem && !item.FullCredits && (d.kind == "movie" || d.kind == "show"),
		wantRelated:     relatedPage == nil,
		logoWait:        900 * time.Millisecond,
		resolveOnline:   resolveOnline,
		artAPI:          artAPI,
		localSrv:        localSrv,
	})
	if en.unauth {
		return map[string]any{"status": "reauth"}
	}
	if relatedPage == nil && en.relatedPage != nil {
		relatedPage = en.relatedPage
	}
	if en.fullItem != nil && hasItem {
		item.MergeCredits(en.fullItem)
	}
	finalLogoRaw := rawLogo
	if finalLogoRaw == "" {
		finalLogoRaw = en.rawLogo
	}
	if hasItem && item.ClearLogo == "" && finalLogoRaw != "" {
		item.ClearLogo = finalLogoRaw
	}
	decorate := func(page *media.Page) {
		if page != nil {
			p.decoratePage(ctx, s.Scope, artAPI, localSrv, page)
		}
	}
	if hasItem {
		single := media.Page{Items: []media.Item{item}}
		decorate(&single)
		item = single.Items[0]
	}
	decorate(seasonsPage)
	decorate(episodesPage)
	decorate(relatedPage)
	decorate(collectionPage)

	out := map[string]any{"status": "detail_bundle"}
	if hasItem {
		out["item"] = item
	}
	if seasonsPage != nil {
		out["seasons"] = seasonsPage
		out["seasonIndex"] = seasonIdx
	}
	if episodesPage != nil {
		out["episodes"] = episodesPage
		out["episodeIndex"] = episodeIdx
	}
	if en.versions != nil {
		out["versions"] = en.versions
	} else {
		out["versions"] = []media.Version{}
	}
	if len(en.markers) > 0 {
		out["markers"] = en.markers
	}
	if len(en.extras) > 0 {
		out["extras"] = en.extras
	}
	if finalLogoRaw != "" {
		if resolved := p.localLogoFile(s.Scope, artAPI, localSrv, finalLogoRaw); resolved != "" {
			out["clearLogo"] = resolved
		}
	}
	if relatedPage != nil {
		out["related"] = relatedPage
	}
	if collectionPage != nil && len(collectionPage.Items) > 0 {
		out["collectionTag"] = collectionTag
		out["collection"] = collectionPage
	}
	return out
}

// detailLocal builds a complete Detail screen payload purely from local SQLite
// and local disk ClearLogo cache with zero network I/O (< 15ms), returning
// {"status":"miss"} immediately if the item or its seasons/episodes are not
// yet synced locally.
func (p *player) detailLocal(ctx context.Context, dir string, s session, args []string) any {
	d, errStatus := parseDetailArgs(s, args)
	if errStatus != "" {
		return map[string]any{"status": errStatus}
	}
	if p.db == nil {
		return map[string]any{"status": "miss"}
	}
	prov, err := openProvider(s)
	if err != nil {
		return map[string]any{"status": "corrupt_session"}
	}
	artAPI := p.artwork(dir, s, prov)
	localSrv := media.Server{Provider: s.providerKind(), ClientIdentifier: d.serverID}

	var (
		item         media.Item
		hasItem      bool
		seasonsPage  *media.Page
		seasonIdx    int
		episodesPage *media.Page
		episodeIdx   int
		playKey      string
		rawLogo      string
	)
	if d.kind != "season" {
		it, e := p.db.Item(ctx, s.Scope, d.serverID, d.key)
		if errors.Is(e, store.ErrMissing) {
			return map[string]any{"status": "miss"}
		}
		if e != nil {
			return map[string]any{"status": "storage_error"}
		}
		item = it
		hasItem = true
		rawLogo = item.ClearLogo
	}

	if d.kind == "show" {
		sp, st := p.readLocalListPage(ctx, s.Scope, d.serverID, "season", d.key, focusOrAuto(d.targetSeason))
		if st != "" {
			return map[string]any{"status": st}
		}
		seasonsPage = sp
		seasonIdx = selectSeasonIndex(seasonsPage.Items, seasonsPage.FocusKey, d.targetSeason)
		if len(seasonsPage.Items) > 0 {
			seasonKey := seasonsPage.Items[seasonIdx].RatingKey
			ep, st := p.readLocalListPage(ctx, s.Scope, d.serverID, "episode", seasonKey, focusOrAuto(d.targetEpisode))
			if st != "" {
				return map[string]any{"status": st}
			}
			episodesPage = ep
			if e := p.db.AttachCredits(ctx, s.Scope, d.serverID, episodesPage.Items); e != nil {
				return map[string]any{"status": "storage_error"}
			}
			episodeIdx = selectEpisodeIndex(episodesPage.Items, episodesPage.FocusKey, d.targetEpisode)
			if len(episodesPage.Items) > 0 {
				playKey = episodesPage.Items[episodeIdx].RatingKey
			}
		}
	} else if d.kind == "season" {
		ep, st := p.readLocalListPage(ctx, s.Scope, d.serverID, "episode", d.key, focusOrAuto(d.targetEpisode))
		if st != "" {
			return map[string]any{"status": st}
		}
		episodesPage = ep
		if e := p.db.AttachCredits(ctx, s.Scope, d.serverID, episodesPage.Items); e != nil {
			return map[string]any{"status": "storage_error"}
		}
		episodeIdx = selectEpisodeIndex(episodesPage.Items, episodesPage.FocusKey, d.targetEpisode)
		if len(episodesPage.Items) > 0 {
			playKey = episodesPage.Items[episodeIdx].RatingKey
		}
	} else {
		playKey = item.RatingKey
	}

	relatedPage, collectionTag, collectionPage, dbStatus := p.loadLocalCollectionAndRelated(ctx, s.Scope, d.serverID, d.kind, d.key, item)
	if dbStatus != "" {
		return map[string]any{"status": dbStatus}
	}

	localLogo := p.localLogoFile(s.Scope, artAPI, localSrv, rawLogo)
	if hasItem {
		item.ClearLogo = ""
	}
	decorate := func(page *media.Page) {
		if page != nil {
			p.decoratePage(ctx, s.Scope, artAPI, localSrv, page)
		}
	}
	if hasItem {
		single := media.Page{Items: []media.Item{item}}
		decorate(&single)
		item = single.Items[0]
		item.ClearLogo = localLogo
	}
	decorate(seasonsPage)
	decorate(episodesPage)
	decorate(relatedPage)
	decorate(collectionPage)

	out := map[string]any{
		"status":       "detail_local",
		"versions":     []media.Version{},
		"playKey":      playKey,
		"needsCredits": hasItem && !item.FullCredits && (d.kind == "movie" || d.kind == "show"),
	}
	if hasItem {
		out["item"] = item
	}
	if seasonsPage != nil {
		out["seasons"] = seasonsPage
		out["seasonIndex"] = seasonIdx
	}
	if episodesPage != nil {
		out["episodes"] = episodesPage
		out["episodeIndex"] = episodeIdx
	}
	if localLogo != "" {
		out["clearLogo"] = localLogo
	}
	if relatedPage != nil {
		out["related"] = relatedPage
	}
	if collectionPage != nil && len(collectionPage.Items) > 0 {
		out["collectionTag"] = collectionTag
		out["collection"] = collectionPage
	}
	return out
}

// detailEnrich runs online-only enrichment (live audio/subtitle tracks, extras,
// missing full credits, disk ClearLogo pre-warm, and online Related fallback)
// silently in the background AFTER detailLocal has already opened the page.
func (p *player) detailEnrich(ctx context.Context, dir string, s session, args []string) any {
	if len(args) < 4 || len(args) > 5 {
		return map[string]any{"status": "invalid"}
	}
	serverID, kind, key, playKey := args[0], args[1], args[2], args[3]
	wantRelated := len(args) == 5 && args[4] == "1"
	if serverID == "" || serverID != s.LastServer || !media.ValidKey(key) {
		return map[string]any{"status": "invalid"}
	}
	if kind != "movie" && kind != "show" && kind != "season" && kind != "episode" {
		return map[string]any{"status": "invalid"}
	}
	if playKey != "" && !media.ValidKey(playKey) {
		return map[string]any{"status": "invalid"}
	}
	if s.Token == "" {
		return map[string]any{"status": "login"}
	}
	api, srv, err := p.selectedServer(ctx, s, serverID)
	if err != nil {
		if errors.Is(err, media.ErrUnauthorized) {
			return map[string]any{"status": "reauth"}
		}
		return map[string]any{"status": "unavailable"}
	}
	prov, perr := openProvider(s)
	if perr != nil {
		return map[string]any{"status": "corrupt_session"}
	}
	artAPI := p.artwork(dir, s, prov)
	localSrv := media.Server{Provider: s.providerKind(), ClientIdentifier: serverID}

	var localItem media.Item
	hasLocal := false
	rawLogo := ""
	if p.db != nil && kind != "season" {
		if it, e := p.db.Item(ctx, s.Scope, serverID, key); e == nil {
			localItem = it
			hasLocal = true
			rawLogo = it.ClearLogo
		} else if !errors.Is(e, store.ErrMissing) {
			return map[string]any{"status": "storage_error"}
		}
	}

	enrichCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	en := p.runOnlineEnrich(enrichCtx, onlineEnrichParams{
		scope:           s.Scope,
		serverID:        serverID,
		kind:            kind,
		key:             key,
		playKey:         playKey,
		rawLogo:         rawLogo,
		needFullCredits: hasLocal && !localItem.FullCredits && (kind == "movie" || kind == "show"),
		wantRelated:     wantRelated,
		resolveOnline: func(context.Context) (media.Provider, media.Server, error) {
			return api, srv, nil
		},
		artAPI:   artAPI,
		localSrv: localSrv,
	})
	if en.unauth {
		return map[string]any{"status": "reauth"}
	}

	out := map[string]any{"status": "detail_enrich"}
	if en.versions != nil {
		out["versions"] = en.versions
	} else {
		out["versions"] = []media.Version{}
	}
	if len(en.markers) > 0 {
		out["markers"] = en.markers
	}
	if len(en.extras) > 0 {
		out["extras"] = en.extras
	}
	if en.warmedLogo != "" {
		out["clearLogo"] = en.warmedLogo
	}
	if en.fullItem != nil {
		target := *en.fullItem
		if hasLocal {
			localItem.MergeCredits(en.fullItem)
			target = localItem
		}
		single := media.Page{Items: []media.Item{target}}
		p.decoratePage(ctx, s.Scope, artAPI, localSrv, &single)
		out["item"] = single.Items[0]
	}
	if en.relatedPage != nil {
		p.decoratePage(ctx, s.Scope, artAPI, localSrv, en.relatedPage)
		out["related"] = en.relatedPage
	}
	return out
}
