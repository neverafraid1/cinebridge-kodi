package main

import (
	"context"
	"errors"
	"github.com/neverafraid1/cinebridge-kodi/internal/media"
	"github.com/neverafraid1/cinebridge-kodi/internal/store"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

type library interface {
	Servers(context.Context, string) ([]media.Server, error)
	Sections(context.Context, media.Server) ([]media.Section, error)
	Page(context.Context, media.Server, media.Query) (media.Page, error)
}
type choice struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Offline bool   `json:"offline"`
}
type view struct {
	ChooseSync bool `json:"chooseSync,omitempty"`
	serverRef  *media.Server
	Server     string             `json:"server,omitempty"`
	Page       *media.Page        `json:"page,omitempty"`
	Item       *media.Item        `json:"item,omitempty"`
	Status     string             `json:"status"`
	Last       string             `json:"last,omitempty"`
	Servers    []choice           `json:"servers,omitempty"`
	Name       string             `json:"name,omitempty"`
	Sections   []media.Section    `json:"sections,omitempty"`
	Letters    []media.JumpLetter `json:"letters,omitempty"`
	Total      *int               `json:"total,omitempty"`
}

func applyGenreArg(q *media.Query, raw string) bool {
	if label, ok := strings.CutPrefix(raw, "local:"); ok {
		if label == "" {
			return false
		}
		q.LocalGenre = label
		return true
	}
	q.Genre = raw
	return true
}

func browse(ctx context.Context, dir, action string, args []string) view {
	return browseWithStore(ctx, dir, action, args, nil, nil)
}
func browseWithStore(ctx context.Context, dir, action string, args []string, db *store.Store, cache *discovery) view {
	path := filepath.Join(dir, "session.json")
	s, err := readSession(dir)
	if errors.Is(err, os.ErrNotExist) {
		return view{Status: "login"}
	}
	if err != nil && !errors.Is(err, errCorruptSession) {
		return view{Status: "storage_error"}
	}
	if errors.Is(err, errCorruptSession) || s.ClientID == "" {
		if action != "reset_session" {
			return view{Status: "corrupt_session"}
		}
		id, e := randomID()
		if e == nil && save(path, session{ClientID: id}) == nil {
			return view{Status: "login"}
		}
		return view{Status: "storage_error"}
	}
	if action == "logout" {
		if save(path, session{ClientID: s.ClientID}) != nil {
			return view{Status: "storage_error"}
		}
		return view{Status: "login"}
	}
	if s.Token == "" {
		return view{Status: "login"}
	}
	if s.Scope == "" {
		if cache != nil && action != "home" && action != "select" {
			return view{Status: "invalid"}
		}
		s.Scope, err = randomID()
		if err != nil || save(path, s) != nil {
			return view{Status: "storage_error"}
		}
	}
	prov, err := openProvider(s)
	if err != nil {
		return view{Status: "corrupt_session"}
	}
	api := browseAPI{Provider: prov, cache: cache, scope: s.Scope, fresh: action == "servers" || action == "select"}
	if action == "page" || action == "shelf" {
		if (len(args) != 5 && len(args) != 6 && len(args) != 8 && len(args) != 9) || args[0] == "" || args[0] != s.LastServer {
			return view{Status: "invalid"}
		}
		start, e1 := strconv.Atoi(args[3])
		size, e2 := strconv.Atoi(args[4])
		q := media.Query{Kind: args[1], Key: args[2], Start: start, Size: size}
		if len(args) == 6 {
			if start != 0 || (q.Kind != "season" && q.Kind != "episode") || (args[5] != "auto" && !media.ValidKey(args[5])) {
				return view{Status: "invalid"}
			}
			q.FocusKey = args[5]
		}
		if len(args) >= 8 {
			q.Search, q.Sort, q.Filter = args[5], args[6], args[7]
		}
		if len(args) == 9 && !applyGenreArg(&q, args[8]) {
			return view{Status: "invalid"}
		}
		if e1 != nil || e2 != nil || !q.Valid() {
			return view{Status: "invalid"}
		}
		if action == "shelf" {
			return openShelfWithStore(ctx, api, s, args[0], q, db)
		}
		return openPageWithStore(ctx, api, s, args[0], q, db)
	}
	if action == "genres" {
		if len(args) != 5 || args[0] == "" || args[0] != s.LastServer {
			return view{Status: "invalid"}
		}
		start, e1 := strconv.Atoi(args[3])
		size, e2 := strconv.Atoi(args[4])
		if !media.ValidKey(args[2]) || e1 != nil || e2 != nil || start < 0 || start > 1<<31-1 || size < 1 || size > media.PageSize || (args[1] != "movie" && args[1] != "show") {
			return view{Status: "invalid"}
		}
		if db != nil {
			if err := db.CheckLocal(ctx, s.Scope, args[0], args[2], args[1]); err == nil {
				l := store.List{Scope: s.Scope, Server: args[0], Kind: args[1], Key: args[2]}
				if page, e := db.Genres(ctx, l, start, size); e == nil {
					return view{Status: "genres", Server: args[0], Page: &page}
				} else if e != store.ErrMissing {
					return view{Status: "storage_error"}
				}
			} else if err != store.ErrMissing {
				return view{Status: "storage_error"}
			}
		}
		return openGenres(ctx, api, s, args[0], args[2], start, size)
	}
	if action == "letters" {
		if len(args) != 7 || args[0] == "" || args[0] != s.LastServer {
			return view{Status: "invalid"}
		}
		q := media.Query{Kind: args[1], Key: args[2], Start: 0, Size: 1, Search: args[3], Sort: args[4], Filter: args[5]}
		if !applyGenreArg(&q, args[6]) || !q.Valid() || (q.Kind != "movie" && q.Kind != "show") {
			return view{Status: "invalid"}
		}
		if db != nil {
			if err := db.CheckLocal(ctx, s.Scope, args[0], args[2], args[1]); err == nil {
				l := store.List{Scope: s.Scope, Server: args[0], Kind: args[1], Key: args[2]}
				if letters, total, e := db.JumpIndex(ctx, l, q); e == nil {
					return view{Status: "letters", Server: args[0], Letters: letters, Total: &total}
				} else if e != store.ErrMissing {
					return view{Status: "storage_error"}
				}
			} else if err != store.ErrMissing {
				return view{Status: "storage_error"}
			}
		}
		if q.LocalGenre != "" {
			return view{Status: "invalid"}
		}
		if q.Sort != "" && q.Sort != "title" {
			return view{Status: "letters", Server: args[0], Letters: []media.JumpLetter{}}
		}
		servers, err := api.Servers(ctx, s.Token)
		if err == media.ErrUnauthorized {
			return view{Status: "reauth"}
		}
		if err != nil {
			return view{Status: "network_error"}
		}
		for _, srv := range servers {
			if srv.ClientIdentifier == args[0] {
				letters, total, err := api.FirstCharacters(ctx, srv, q)
				if err == media.ErrUnauthorized {
					return view{Status: "reauth"}
				}
				if err != nil {
					return view{Status: "unavailable"}
				}
				return view{Status: "letters", Server: args[0], Letters: letters, Total: &total}
			}
		}
		return view{Status: "unavailable"}
	}
	if action == "collection_items" {
		if db == nil || len(args) != 4 || args[0] == "" || args[0] != s.LastServer || (args[1] != "movie" && args[1] != "show") || args[2] == "" {
			return view{Status: "invalid"}
		}
		page, e := db.CollectionItems(ctx, s.Scope, args[0], args[1], args[2], args[3], 20)
		if e != nil && !errors.Is(e, store.ErrMissing) {
			return view{Status: "storage_error"}
		}
		srv := media.Server{Provider: s.providerKind(), ClientIdentifier: args[0]}
		return view{Status: "collection_items", Server: args[0], Page: &page, serverRef: &srv}
	}
	if action == "random" {
		if db == nil || len(args) != 6 || args[0] == "" || args[0] != s.LastServer {
			return view{Status: "invalid"}
		}
		q := media.Query{Kind: args[1], Key: args[2], Start: 0, Size: 1, Search: args[3], Filter: args[4]}
		if !applyGenreArg(&q, args[5]) || !q.Valid() || (q.Kind != "movie" && q.Kind != "show") {
			return view{Status: "invalid"}
		}
		l := store.List{Scope: s.Scope, Server: args[0], Kind: q.Kind, Key: q.Key}
		item, e := db.RandomItem(ctx, l, q)
		if errors.Is(e, store.ErrMissing) {
			return view{Status: "empty"}
		}
		if e != nil {
			return view{Status: "storage_error"}
		}
		srv := media.Server{Provider: s.providerKind(), ClientIdentifier: args[0]}
		return view{Status: "random", Server: args[0], Item: &item, serverRef: &srv}
	}
	if action == "next_up" {
		if len(args) != 2 || args[0] == "" || args[0] != s.LastServer || !media.ValidKey(args[1]) {
			return view{Status: "invalid"}
		}
		if db != nil {
			item, e := db.NextUpForShow(ctx, s.Scope, args[0], args[1])
			if e == nil {
				srv := media.Server{Provider: s.providerKind(), ClientIdentifier: args[0]}
				return view{Status: "next_up", Server: args[0], Item: &item, serverRef: &srv}
			}
			if e != store.ErrMissing {
				return view{Status: "storage_error"}
			}
		}
		// Online fallback when the show is not synced locally (cold start / online-only).
		servers, err := api.Servers(ctx, s.Token)
		if err == media.ErrUnauthorized {
			return view{Status: "reauth"}
		}
		if err != nil {
			return view{Status: "network_error"}
		}
		for _, srv := range servers {
			if srv.ClientIdentifier != args[0] {
				continue
			}
			seasons, err := fetchOnlineFocusedPage(ctx, api, srv, media.Query{Kind: "season", Key: args[1], Start: 0, Size: 50, FocusKey: "auto"})
			if err == media.ErrUnauthorized {
				return view{Status: "reauth"}
			}
			if err != nil {
				return view{Status: "unavailable"}
			}
			if len(seasons.Items) == 0 {
				return view{Status: "empty"}
			}
			sIdx := selectSeasonIndex(seasons.Items, seasons.FocusKey, "")
			eps, err := fetchOnlineFocusedPage(ctx, api, srv, media.Query{Kind: "episode", Key: seasons.Items[sIdx].RatingKey, Start: 0, Size: 50, FocusKey: "auto"})
			if err == media.ErrUnauthorized {
				return view{Status: "reauth"}
			}
			if err != nil {
				return view{Status: "unavailable"}
			}
			if len(eps.Items) == 0 {
				return view{Status: "empty"}
			}
			eIdx := selectEpisodeIndex(eps.Items, eps.FocusKey, "")
			chosen := eps.Items[eIdx]
			return view{Status: "next_up", Server: args[0], Item: &chosen, serverRef: &srv}
		}
		return view{Status: "unavailable"}
	}
	if action == "hub" {
		if (len(args) != 4 && len(args) != 5 && !(len(args) == 6 && args[1] == "actor")) || args[0] == "" || args[0] != s.LastServer {
			return view{Status: "invalid"}
		}
		search := ""
		if len(args) >= 5 {
			search = args[4]
		}
		start, e1 := strconv.Atoi(args[2])
		size, e2 := strconv.Atoi(args[3])
		if e1 != nil || e2 != nil || start < 0 || start > 1<<31-1 || size < 1 || size > media.PageSize || (args[1] != "continue" && args[1] != "recent" && args[1] != "search" && args[1] != "actor" && args[1] != "top_unwatched") {
			return view{Status: "invalid"}
		}
		if args[1] == "top_unwatched" {
			if db == nil {
				return view{Status: "invalid"}
			}
			y, m, d := time.Now().Date()
			seed := int64(y*10000 + int(m)*100 + d)
			page, e := db.CuratedHub(ctx, s.Scope, args[0], "top_unwatched", seed, start, size)
			if e != nil && e != store.ErrMissing {
				return view{Status: "storage_error"}
			}
			return view{Status: "hub", Server: args[0], Page: &page, serverRef: &media.Server{Provider: s.providerKind(), ClientIdentifier: args[0]}}
		}
		if args[1] == "search" && db != nil {
			if strings.TrimSpace(search) == "" || len(search) > 300 {
				return view{Status: "invalid"}
			}
			selected, _, err := db.Selection(ctx, s.Scope, args[0])
			if err != nil {
				return view{Status: "storage_error"}
			}
			if selected == nil || len(selected) > 0 {
				hasLocal, le := db.HasLocalCatalogue(ctx, s.Scope, args[0])
				if le != nil {
					return view{Status: "storage_error"}
				}
				if hasLocal {
					page, e := db.SearchTitles(ctx, s.Scope, args[0], search, start, size)
					if e != nil {
						return view{Status: "storage_error"}
					}
					if start == 0 {
						people, pe := db.SearchPeople(ctx, s.Scope, args[0], search, 12)
						if pe != nil {
							return view{Status: "storage_error"}
						}
						page.People = people
					}
					return view{Status: "hub", Server: args[0], Page: &page, serverRef: &media.Server{Provider: s.providerKind(), ClientIdentifier: args[0]}}
				}
			}
		}
		if args[1] == "actor" {
			if db == nil || strings.TrimSpace(search) == "" {
				return view{Status: "invalid"}
			}
			person := ""
			if len(args) == 6 {
				person = args[5]
			}
			page, err := db.Filmography(ctx, s.Scope, args[0], search, person, start, size)
			if err != nil {
				return view{Status: "storage_error"}
			}
			return view{Status: "hub", Server: args[0], Page: &page, serverRef: &media.Server{Provider: s.providerKind(), ClientIdentifier: args[0]}}
		}
		return openHub(ctx, api, s, args[0], args[1], search, start, size)
	}
	if action == "collections" {
		if len(args) != 5 || args[0] == "" || args[0] != s.LastServer {
			return view{Status: "invalid"}
		}
		start, e1 := strconv.Atoi(args[3])
		size, e2 := strconv.Atoi(args[4])
		if !media.ValidKey(args[2]) || e1 != nil || e2 != nil || start < 0 || start > 1<<31-1 || size < 1 || size > media.PageSize || (args[1] != "list" && args[1] != "items") {
			return view{Status: "invalid"}
		}
		return openCollections(ctx, api, s, args[0], args[1], args[2], start, size)
	}
	requested := ""
	switch action {
	case "home":
		requested = s.LastServer
		if db != nil && requested != "" {
			selected, _, e := db.Selection(ctx, s.Scope, requested)
			name, sections, err := db.Libraries(ctx, s.Scope, requested)
			if e != nil || (err != nil && err != store.ErrMissing) {
				return view{Status: "storage_error"}
			}
			if name != "" && (selected == nil || len(selected) > 0) {
				return view{Status: "sections", Name: name, Sections: sections, Server: requested}
			}
		}
	case "servers":
	case "select":
		if len(args) == 1 {
			requested = args[0]
		}
	default:
		return view{Status: "invalid"}
	}
	// The service commits after draining the old generation.
	if cache != nil && action == "select" {
		path = ""
	}
	v := openServer(ctx, api, path, s, requested)
	if db != nil && v.Status == "sections" && action == "home" {
		if err := db.SaveLibraries(ctx, s.Scope, v.Server, v.Name, v.Sections); err != nil {
			return view{Status: "storage_error"}
		}
	}
	return v
}

type genreLibrary interface {
	library
	Genres(context.Context, media.Server, string, int, int) (media.Page, error)
}

func openGenres(ctx context.Context, api genreLibrary, s session, id, section string, start, size int) view {
	if id == "" || id != s.LastServer || !media.ValidKey(section) || start < 0 || start > 1<<31-1 || size < 1 || size > media.PageSize {
		return view{Status: "invalid"}
	}
	return openServerRows(ctx, api, s, id, "genres", func(srv media.Server) (media.Page, error) {
		return api.Genres(ctx, srv, section, start, size)
	})
}

type collectionLibrary interface {
	library
	Collections(context.Context, media.Server, string, string, int, int) (media.Page, error)
}

func openCollections(ctx context.Context, api collectionLibrary, s session, id, kind, key string, start, size int) view {
	if id == "" || id != s.LastServer || !media.ValidKey(key) || (kind != "list" && kind != "items") || start < 0 || start > 1<<31-1 || size < 1 || size > media.PageSize {
		return view{Status: "invalid"}
	}
	return openServerRows(ctx, api, s, id, "collections", func(srv media.Server) (media.Page, error) {
		return api.Collections(ctx, srv, kind, key, start, size)
	})
}

type hubLibrary interface {
	library
	Hub(context.Context, media.Server, string, string, int, int) (media.Page, error)
}

func openHub(ctx context.Context, api hubLibrary, s session, id, hub, search string, start, size int) view {
	if id == "" || id != s.LastServer || (hub != "continue" && hub != "recent" && hub != "search") || start < 0 || start > 1<<31-1 || size < 1 || size > media.PageSize {
		return view{Status: "invalid"}
	}
	return openServerRows(ctx, api, s, id, "hub", func(srv media.Server) (media.Page, error) {
		return api.Hub(ctx, srv, hub, search, start, size)
	})
}

func openServerRows(ctx context.Context, api library, s session, id, status string, load func(media.Server) (media.Page, error)) view {
	servers, err := api.Servers(ctx, s.Token)
	if err == media.ErrUnauthorized {
		return view{Status: "reauth"}
	}
	if err != nil {
		return view{Status: "network_error"}
	}
	for _, srv := range servers {
		if srv.ClientIdentifier == id {
			page, err := load(srv)
			if err == nil {
				return view{Status: status, Server: id, Page: &page, serverRef: &srv}
			}
			if err == media.ErrUnauthorized {
				return view{Status: "reauth"}
			}
			break
		}
	}
	v := view{Status: "unavailable", Last: s.LastServer}
	for _, srv := range servers {
		v.Servers = append(v.Servers, choice{srv.ClientIdentifier, srv.Name, srv.Presence != nil && !*srv.Presence})
	}
	return v
}

func openServer(ctx context.Context, api library, path string, s session, requested string) view {
	servers, err := api.Servers(ctx, s.Token)
	if err == media.ErrUnauthorized {
		return view{Status: "reauth"}
	}
	if err != nil {
		return view{Status: "network_error"}
	}
	v := view{Status: "servers", Last: s.LastServer}
	if requested != "" {
		v.Status = "unavailable"
	}
	for _, srv := range servers {
		id := srv.ClientIdentifier
		v.Servers = append(v.Servers, choice{id, srv.Name, srv.Presence != nil && !*srv.Presence})
		if requested == "" || id != requested {
			continue
		}
		sections, err := api.Sections(ctx, srv)
		if err != nil {
			continue
		}
		if path != "" && s.LastServer != id {
			s.LastServer = id
			if save(path, s) != nil {
				return view{Status: "storage_error"}
			}
		}
		return view{Status: "sections", Server: id, Name: srv.Name, Sections: sections}
	}
	return v
}

func openPage(ctx context.Context, api library, s session, id string, q media.Query) view {
	return openPageWithStore(ctx, api, s, id, q, nil)
}
func openPageWithStore(ctx context.Context, api library, s session, id string, q media.Query, db *store.Store) view {
	if id == "" || id != s.LastServer || !q.Valid() {
		return view{Status: "invalid"}
	}
	if db != nil && s.Scope != "" && q.Genre == "" {
		l := store.List{Scope: s.Scope, Server: id, Kind: q.Kind, Key: q.Key}
		section, e := db.Section(ctx, l)
		if e == nil {
			e = db.CheckLocal(ctx, s.Scope, id, section, q.Kind)
		}
		if e == nil {
			var page media.Page
			page, e = db.QueryPage(ctx, l, q)
			if e == nil {
				return view{Status: "page", Server: id, Page: &page, serverRef: &media.Server{Provider: s.providerKind(), ClientIdentifier: id}}
			}
		}
		if !errors.Is(e, store.ErrMissing) {
			return view{Status: "storage_error"}
		}
	}
	if q.LocalGenre != "" {
		return view{Status: "invalid"}
	}
	return openServerRows(ctx, api, s, id, "page", func(srv media.Server) (media.Page, error) {
		return fetchOnlineFocusedPage(ctx, api, srv, q)
	})
}

func onlinePageCandidate(kind string, items []media.Item, focus string) (string, bool) {
	if len(items) == 0 {
		return "", false
	}
	if focus != "" && focus != "auto" {
		for _, r := range items {
			if r.RatingKey == focus {
				return r.RatingKey, true
			}
		}
		return "", false
	}
	for _, r := range items {
		if r.ViewOffset > 0 {
			return r.RatingKey, true
		}
	}
	if kind == "season" {
		for _, r := range items {
			if r.Index != nil && int(*r.Index) == 0 {
				continue
			}
			leaf, viewed := 1, 0
			if r.LeafCount != nil {
				leaf = int(*r.LeafCount)
			}
			if r.ViewedLeafCount != nil {
				viewed = int(*r.ViewedLeafCount)
			}
			if leaf > 0 && viewed < leaf {
				return r.RatingKey, true
			}
		}
		return "", false
	}
	for _, r := range items {
		if r.ViewCount == 0 {
			return r.RatingKey, true
		}
	}
	return "", false
}

func fetchOnlineFocusedPage(ctx context.Context, api library, srv media.Server, q media.Query) (media.Page, error) {
	baseQ := q
	baseQ.FocusKey = ""
	first, err := api.Page(ctx, srv, baseQ)
	if err != nil || q.FocusKey == "" || q.Start > 0 || len(first.Items) == 0 {
		return first, err
	}
	if hit, ok := onlinePageCandidate(q.Kind, first.Items, q.FocusKey); ok {
		first.FocusKey = hit
		return first, nil
	}
	cur := first
	prevStart := q.Start
	for pages := 1; pages < 40 && cur.Next > prevStart && cur.Size > 0 && cur.Size <= media.PageSize; pages++ {
		nextQ := baseQ
		nextQ.Start = cur.Next
		nextQ.Size = cur.Size
		prevStart = cur.Next
		nextPage, nerr := api.Page(ctx, srv, nextQ)
		if nerr != nil {
			return media.Page{}, nerr
		}
		if len(nextPage.Items) == 0 {
			break
		}
		if hit, ok := onlinePageCandidate(q.Kind, nextPage.Items, q.FocusKey); ok {
			nextPage.FocusKey = hit
			return nextPage, nil
		}
		cur = nextPage
	}
	return first, nil
}

func openShelfWithStore(ctx context.Context, api library, s session, id string, q media.Query, db *store.Store) view {
	if id == "" || id != s.LastServer || !q.Valid() {
		return view{Status: "invalid"}
	}
	if db != nil && s.Scope != "" && q.Genre == "" && (q.Kind == "movie" || q.Kind == "show") {
		l := store.List{Scope: s.Scope, Server: id, Kind: q.Kind, Key: q.Key}
		section, e := db.Section(ctx, l)
		if e == nil {
			e = db.CheckLocal(ctx, s.Scope, id, section, q.Kind)
		}
		if e == nil {
			wantLetters := q.Start == 0 && (q.Sort == "" || q.Sort == "title")
			page, e := db.ShelfPage(ctx, l, q, wantLetters)
			if e == nil {
				srv := media.Server{Provider: s.providerKind(), ClientIdentifier: id}
				return view{Status: "page", Server: id, Page: &page, serverRef: &srv}
			}
			if !errors.Is(e, store.ErrMissing) {
				return view{Status: "storage_error"}
			}
		} else if !errors.Is(e, store.ErrMissing) {
			return view{Status: "storage_error"}
		}
	}
	return openPageWithStore(ctx, api, s, id, q, db)
}

func homeShelves(ctx context.Context, dir string, args []string, db *store.Store, cache *discovery, player *player) map[string]any {
	s, err := readSession(dir)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]any{"status": "login"}
	}
	if err != nil && !errors.Is(err, errCorruptSession) {
		return map[string]any{"status": "storage_error"}
	}
	if errors.Is(err, errCorruptSession) || s.ClientID == "" {
		return map[string]any{"status": "corrupt_session"}
	}
	if s.Token == "" {
		return map[string]any{"status": "login"}
	}
	if (len(args) != 1 && len(args) != 2) || args[0] == "" || args[0] != s.LastServer || s.Scope == "" {
		return map[string]any{"status": "invalid"}
	}
	size := 24
	if len(args) == 2 {
		n, e := strconv.Atoi(args[1])
		if e != nil || n < 1 || n > media.PageSize {
			return map[string]any{"status": "invalid"}
		}
		size = n
	}
	prov, err := openProvider(s)
	if err != nil {
		return map[string]any{"status": "corrupt_session"}
	}
	serverID := args[0]
	api := browseAPI{Provider: prov, cache: cache, scope: s.Scope}
	names := [3]string{"continue", "recent", "top_unwatched"}
	var views [3]view
	var wg sync.WaitGroup
	wg.Add(3)
	for idx, kind := range names {
		go func(i int, hub string) {
			defer wg.Done()
			if hub == "top_unwatched" {
				if db == nil {
					views[i] = view{Status: "invalid"}
					return
				}
				y, m, d := time.Now().Date()
				seed := int64(y*10000 + int(m)*100 + d)
				page, e := db.CuratedHub(ctx, s.Scope, serverID, "top_unwatched", seed, 0, size)
				if e != nil && !errors.Is(e, store.ErrMissing) {
					views[i] = view{Status: "storage_error"}
					return
				}
				srv := media.Server{Provider: s.providerKind(), ClientIdentifier: serverID}
				views[i] = view{Status: "hub", Server: serverID, Page: &page, serverRef: &srv}
				return
			}
			views[i] = openHub(ctx, api, s, serverID, hub, "", 0, size)
		}(idx, kind)
	}
	wg.Wait()

	clearCache := false
	var resolvedSrv *media.Server
	for i := range views {
		if views[i].Status == "reauth" {
			if cache != nil {
				cache.clear()
			}
			return map[string]any{"status": "reauth"}
		}
		if views[i].Status == "unavailable" {
			clearCache = true
		}
		if resolvedSrv == nil && views[i].serverRef != nil && views[i].serverRef.AccessToken != "" {
			resolvedSrv = views[i].serverRef
		}
	}
	if clearCache && cache != nil {
		cache.clear()
	}

	shelves := make(map[string]any, 3)
	var localArt imageSource
	if player != nil {
		localArt = player.artwork(dir, s, prov)
	}
	for i, hub := range names {
		v := &views[i]
		if v.Page != nil && v.serverRef != nil {
			if player != nil {
				srvRef := v.serverRef
				var imgAPI imageSource = prov
				if srvRef.AccessToken == "" {
					if resolvedSrv != nil {
						srvRef = resolvedSrv
					} else {
						imgAPI = localArt
					}
				}
				player.decoratePage(ctx, s.Scope, imgAPI, *srvRef, v.Page)
			}
			shelves[hub] = map[string]any{"status": "ok", "page": v.Page}
		} else {
			shelves[hub] = map[string]any{"status": v.Status}
		}
	}
	return map[string]any{"status": "home_shelves", "server": serverID, "shelves": shelves}
}

const (
	discoverySoftTTL = 5 * time.Minute
	discoveryHardTTL = 30 * time.Minute
	discoveryBackoff = 1 * time.Minute
)

type lookup struct {
	scope   string
	done    chan struct{}
	servers []media.Server
	err     error
}
type discovery struct {
	parent    context.Context
	bgCancel  context.CancelFunc
	flight    *lookup
	mu        sync.Mutex
	scope     string
	softUntil time.Time
	until     time.Time
	servers   []media.Server
}
type browseAPI struct {
	media.Provider
	cache *discovery
	scope string
	fresh bool
}

func (a browseAPI) Servers(ctx context.Context, token string) ([]media.Server, error) {
	if a.cache == nil {
		return a.Provider.Servers(ctx, token)
	}
	bg := func(bgCtx context.Context) ([]media.Server, error) {
		attempt, cancel := context.WithTimeout(bgCtx, 15*time.Second)
		defer cancel()
		return a.Provider.Servers(attempt, token)
	}
	return a.cache.loadWithRefresh(ctx, a.scope, a.fresh, func() ([]media.Server, error) { return a.Provider.Servers(ctx, token) }, bg)
}
func (c *discovery) clear() {
	c.mu.Lock()
	cancel := c.bgCancel
	c.bgCancel = nil
	c.flight = nil
	c.servers = nil
	c.scope = ""
	c.softUntil = time.Time{}
	c.until = time.Time{}
	c.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}
func (c *discovery) load(ctx context.Context, scope string, fresh bool, fetch func() ([]media.Server, error)) ([]media.Server, error) {
	return c.loadWithRefresh(ctx, scope, fresh, fetch, nil)
}
func (c *discovery) loadWithRefresh(ctx context.Context, scope string, fresh bool, fetch func() ([]media.Server, error), bgFetch func(context.Context) ([]media.Server, error)) ([]media.Server, error) {
	for {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		now := time.Now()
		c.mu.Lock()
		if !fresh && scope != "" && c.scope == scope && now.Before(c.until) {
			rows := c.servers
			if bgFetch != nil && !now.Before(c.softUntil) && c.flight == nil {
				parent := c.parent
				if parent == nil {
					parent = context.Background()
				}
				bgCtx, bgCancel := context.WithCancel(parent)
				c.bgCancel = bgCancel
				f := &lookup{scope: scope, done: make(chan struct{})}
				c.flight = f
				go func() {
					defer bgCancel()
					servers, err := bgFetch(bgCtx)
					f.servers, f.err = servers, err
					c.mu.Lock()
					if c.flight == f {
						c.flight = nil
						c.bgCancel = nil
						if err == nil && c.scope == scope {
							t := time.Now()
							c.servers = servers
							c.softUntil = t.Add(discoverySoftTTL)
							c.until = t.Add(discoveryHardTTL)
						} else if errors.Is(err, media.ErrUnauthorized) && c.scope == scope {
							// Revoked credentials must not be served from stale cache.
							c.scope = ""
							c.servers = nil
							c.softUntil = time.Time{}
							c.until = time.Time{}
						} else if err != nil && c.scope == scope {
							// Back off transient failures instead of storming plex.tv on every request.
							c.softUntil = time.Now().Add(discoveryBackoff)
						}
					}
					close(f.done)
					c.mu.Unlock()
				}()
			}
			c.mu.Unlock()
			return rows, nil
		}
		if f := c.flight; f != nil && f.scope == scope && scope != "" {
			c.mu.Unlock()
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-f.done:
				if f.err == context.Canceled || f.err == context.DeadlineExceeded {
					continue
				}
				return f.servers, f.err
			}
		}
		f := &lookup{scope: scope, done: make(chan struct{})}
		c.flight = f
		c.mu.Unlock()
		f.servers, f.err = fetch()
		if ctx.Err() != nil {
			f.servers = nil
			f.err = ctx.Err()
		}
		c.mu.Lock()
		if c.flight == f {
			c.flight = nil
			if f.err == nil {
				t := time.Now()
				c.scope, c.servers = scope, f.servers
				c.softUntil = t.Add(discoverySoftTTL)
				c.until = t.Add(discoveryHardTTL)
			} else if ctx.Err() == nil && c.scope == scope && (!fresh || errors.Is(f.err, media.ErrUnauthorized)) {
				// Preserve working LAN cache if a manual fresh refresh fails due to transient internet outage,
				// but always clear on auth failure or non-fresh expiry.
				c.scope = ""
				c.servers = nil
				c.softUntil = time.Time{}
				c.until = time.Time{}
			}
		}
		close(f.done)
		c.mu.Unlock()
		return f.servers, f.err
	}
}
