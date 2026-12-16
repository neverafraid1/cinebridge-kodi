package main

import (
	"context"
	"errors"
	"io"
	"os"
	"sync"
	"time"

	"github.com/neverafraid1/cinebridge-kodi/internal/media"
	"github.com/neverafraid1/cinebridge-kodi/internal/store"
)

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

	// Re-check disk under singleflight before hitting the network.
	if local := p.posters.LogoFile(scope, srv.ClientIdentifier, id); local != "" {
		f.path = local
		return local
	}
	// Upgrade legacy extensionless .img logo caches in-place without network I/O.
	if legacy := p.posters.LogoPath(scope, srv.ClientIdentifier, id); legacy != "" {
		if raw, err := os.ReadFile(legacy); err == nil && len(raw) > 0 && len(raw) <= 2<<20 {
			if saved, saveErr := p.posters.SaveLogo(scope, srv.ClientIdentifier, id, raw); saveErr == nil && saved != "" {
				f.path = saved
				return saved
			}
		}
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
	// Prefer partially-watched non-special season first, then first unwatched
	// non-special season, then first non-special season (matching store.page).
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

// detailBundle resolves an entire Detail screen (canonical item, seasons,
// episodes, playback tracks/capsules, ClearLogo on local disk, related titles,
// and franchise collection) in one parallel round-trip so the UI reveals all
// elements atomically in a single frame.
func (p *player) detailBundle(ctx context.Context, dir string, s session, args []string) any {
	if len(args) < 3 || len(args) > 5 {
		return map[string]any{"status": "invalid"}
	}
	serverID, kind, key := args[0], args[1], args[2]
	if serverID == "" || serverID != s.LastServer || !media.ValidKey(key) {
		return map[string]any{"status": "invalid"}
	}
	if kind != "movie" && kind != "show" && kind != "season" && kind != "episode" {
		return map[string]any{"status": "invalid"}
	}
	targetSeason, targetEpisode := "", ""
	if len(args) >= 4 && args[3] != "" {
		if !media.ValidKey(args[3]) {
			return map[string]any{"status": "invalid"}
		}
		targetSeason = args[3]
	}
	if len(args) == 5 && args[4] != "" {
		if !media.ValidKey(args[4]) {
			return map[string]any{"status": "invalid"}
		}
		targetEpisode = args[4]
	}
	if s.Token == "" {
		return map[string]any{"status": "login"}
	}
	prov, err := openProvider(s)
	if err != nil {
		return map[string]any{"status": "corrupt_session"}
	}
	statusFor := func(e error) string {
		if errors.Is(e, media.ErrUnauthorized) {
			return "reauth"
		}
		if errors.Is(e, media.ErrUnsupported) {
			return "unsupported"
		}
		return "unavailable"
	}
	bapi := browseAPI{Provider: prov, cache: p.discovery, scope: s.Scope}
	artAPI := p.artwork(dir, s, prov)
	localSrv := media.Server{Provider: s.providerKind(), ClientIdentifier: serverID}

	var (
		item          media.Item
		hasItem       bool
		seasonsPage   *media.Page
		seasonIdx     int
		episodesPage  *media.Page
		episodeIdx    int
		playKey       string
		rawLogo       string
		onlineSrvOnce sync.Once
		onlineAPI     media.Provider
		onlineSrv     media.Server
		onlineErr     error
	)
	resolveOnline := func(c context.Context) (media.Provider, media.Server, error) {
		onlineSrvOnce.Do(func() {
			onlineAPI, onlineSrv, onlineErr = p.selectedServer(c, s, serverID)
		})
		return onlineAPI, onlineSrv, onlineErr
	}

	// 1. Resolve canonical item (skip when switching seasons on an already-open show).
	if kind != "season" {
		loaded := false
		if p.db != nil {
			if it, e := p.db.Item(ctx, s.Scope, serverID, key); e == nil {
				item = it
				hasItem = true
				loaded = true
			} else if e != store.ErrMissing {
				return map[string]any{"status": "storage_error"}
			}
		}
		if !loaded {
			api, srv, e := resolveOnline(ctx)
			if e != nil {
				return map[string]any{"status": statusFor(e)}
			}
			it, e := api.ItemDetails(ctx, srv, key)
			if e != nil {
				return map[string]any{"status": statusFor(e)}
			}
			item = it
			hasItem = true
		}
		rawLogo = item.ClearLogo
	}

	// 2. Resolve seasons & episodes synchronously from local SQLite (~11ms) or online.
	focusOrAuto := func(v string) string {
		if v != "" {
			return v
		}
		return "auto"
	}
	if kind == "show" {
		sv := openPageWithStore(ctx, bapi, s, serverID, media.Query{
			Kind: "season", Key: key, Start: 0, Size: 30, FocusKey: focusOrAuto(targetSeason),
		}, p.db)
		if sv.Status != "page" || sv.Page == nil {
			return sv
		}
		seasonsPage = sv.Page
		seasonIdx = selectSeasonIndex(seasonsPage.Items, seasonsPage.FocusKey, targetSeason)
		if len(seasonsPage.Items) > 0 {
			seasonKey := seasonsPage.Items[seasonIdx].RatingKey
			ev := openPageWithStore(ctx, bapi, s, serverID, media.Query{
				Kind: "episode", Key: seasonKey, Start: 0, Size: 30, FocusKey: focusOrAuto(targetEpisode),
			}, p.db)
			if ev.Status != "page" || ev.Page == nil {
				return ev
			}
			episodesPage = ev.Page
			if p.db != nil {
				if e := p.db.AttachCredits(ctx, s.Scope, serverID, episodesPage.Items); e != nil {
					return map[string]any{"status": "storage_error"}
				}
			}
			episodeIdx = selectEpisodeIndex(episodesPage.Items, episodesPage.FocusKey, targetEpisode)
			if len(episodesPage.Items) > 0 {
				playKey = episodesPage.Items[episodeIdx].RatingKey
			}
		}
	} else if kind == "season" {
		ev := openPageWithStore(ctx, bapi, s, serverID, media.Query{
			Kind: "episode", Key: key, Start: 0, Size: 30, FocusKey: focusOrAuto(targetEpisode),
		}, p.db)
		if ev.Status != "page" || ev.Page == nil {
			return ev
		}
		episodesPage = ev.Page
		if p.db != nil {
			if e := p.db.AttachCredits(ctx, s.Scope, serverID, episodesPage.Items); e != nil {
				return map[string]any{"status": "storage_error"}
			}
		}
		episodeIdx = selectEpisodeIndex(episodesPage.Items, episodesPage.FocusKey, targetEpisode)
		if len(episodesPage.Items) > 0 {
			playKey = episodesPage.Items[episodeIdx].RatingKey
		}
	} else {
		playKey = item.RatingKey
	}

	// 3. Run play_options, on-demand full credits, ClearLogo disk pre-warm,
	// related, and collection in parallel so Frame 0 has complete localized cast
	// + HD avatars even before background SyncCredits completes.
	enrichCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	var (
		wg             sync.WaitGroup
		versions       []media.Version
		markers        []media.Marker
		extras         []media.Extra
		playLogo       string
		creditLogo     string
		playAuthErr    error
		creditAuthErr  error
		fullItem       *media.Item
		relatedPage    *media.Page
		collectionTag  string
		collectionPage *media.Page
	)
	needFullCredits := hasItem && !item.FullCredits && (kind == "movie" || kind == "show")

	if needFullCredits {
		wg.Add(1)
		go func() {
			defer wg.Done()
			api, srv, e := resolveOnline(enrichCtx)
			if e != nil {
				if errors.Is(e, media.ErrUnauthorized) {
					creditAuthErr = e
				}
				return
			}
			full, e := api.ItemDetails(enrichCtx, srv, key)
			if e != nil {
				if errors.Is(e, media.ErrUnauthorized) {
					creditAuthErr = e
				}
				return
			}
			fullItem = &full
			if p.db != nil {
				_ = p.db.SaveCredits(enrichCtx, s.Scope, serverID, []media.Item{full})
			}
			if rawLogo == "" && full.ClearLogo != "" {
				creditLogo = full.ClearLogo
				_ = p.warmLogo(enrichCtx, s.Scope, api, srv, full.ClearLogo)
			}
		}()
	}

	if playKey != "" {
		wg.Add(1)
		go func() {
			defer wg.Done()
			api, srv, e := resolveOnline(enrichCtx)
			if e != nil {
				if errors.Is(e, media.ErrUnauthorized) {
					playAuthErr = e
				}
				return
			}
			d, e := api.PlaybackDetails(enrichCtx, srv, playKey)
			if e != nil {
				if errors.Is(e, media.ErrUnauthorized) {
					playAuthErr = e
				}
				return
			}
			versions = d.Versions
			markers = d.Markers
			extras = d.Extras
			if rawLogo == "" && kind != "season" {
				logo := d.ClearLogo
				if logo == "" && !needFullCredits && d.Type == "episode" && d.GrandparentRatingKey != "" {
					if parent, err := api.ItemDetails(enrichCtx, srv, d.GrandparentRatingKey); err == nil {
						logo = parent.ClearLogo
						if p.db != nil && parent.RatingKey != "" {
							_ = p.db.SaveCredits(enrichCtx, s.Scope, serverID, []media.Item{parent})
						}
					}
				}
				if logo != "" {
					playLogo = logo
					_ = p.warmLogo(enrichCtx, s.Scope, api, srv, logo)
				}
			}
		}()
	}

	if rawLogo != "" {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = p.warmLogo(enrichCtx, s.Scope, artAPI, localSrv, rawLogo)
		}()
	}

	if kind == "movie" || kind == "show" {
		wg.Add(1)
		go func() {
			defer wg.Done()
			const limit = 16
			if p.db != nil {
				if page, e := p.db.Related(enrichCtx, s.Scope, serverID, key, limit); e == nil {
					relatedPage = &page
					return
				}
			}
			api, srv, e := resolveOnline(enrichCtx)
			if e != nil {
				return
			}
			if page, e := api.Related(enrichCtx, srv, key, limit); e == nil {
				relatedPage = &page
			}
		}()
	}

	if (kind == "movie" || kind == "show") && p.db != nil && len(item.Collection) > 0 {
		tags := item.Collection
		wg.Add(1)
		go func() {
			defer wg.Done()
			for _, tag := range tags {
				if tag.Tag == "" {
					continue
				}
				if page, e := p.db.CollectionItems(enrichCtx, s.Scope, serverID, kind, tag.Tag, key, 20); e == nil && len(page.Items) > 0 {
					collectionTag = tag.Tag
					collectionPage = &page
					return
				}
			}
		}()
	}

	wg.Wait()
	if playAuthErr != nil || creditAuthErr != nil {
		return map[string]any{"status": "reauth"}
	}

	// 4. Merge on-demand full credits & decorate every page once logos are warm on local disk.
	if fullItem != nil && hasItem {
		item.FullCredits = true
		item.Role = fullItem.Role
		item.GuestStar = fullItem.GuestStar
		item.Director = fullItem.Director
		item.Writer = fullItem.Writer
		item.Producer = fullItem.Producer
		if len(fullItem.Ratings) > 0 {
			item.Ratings = fullItem.Ratings
		}
		if fullItem.RatingImage != "" {
			item.RatingImage = fullItem.RatingImage
		}
		if fullItem.AudienceRatingImage != "" {
			item.AudienceRatingImage = fullItem.AudienceRatingImage
		}
		if len(fullItem.Media) > 0 {
			item.Media = fullItem.Media
		}
	}
	finalLogoRaw := rawLogo
	if finalLogoRaw == "" {
		finalLogoRaw = creditLogo
	}
	if finalLogoRaw == "" {
		finalLogoRaw = playLogo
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
	if versions != nil {
		out["versions"] = versions
	} else {
		out["versions"] = []media.Version{}
	}
	if len(markers) > 0 {
		out["markers"] = markers
	}
	if len(extras) > 0 {
		out["extras"] = extras
	}
	if finalLogoRaw != "" {
		if resolved := p.logoURL(s.Scope, artAPI, localSrv, finalLogoRaw); resolved != "" {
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
