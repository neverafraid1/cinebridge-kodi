package main

import (
	"context"
	"encoding/json"
	"github.com/neverafraid1/plexbridge-kodi/internal/plex"
	"github.com/neverafraid1/plexbridge-kodi/internal/store"
	"os"
	"path/filepath"
	"strconv"
)

type library interface {
	Servers(context.Context, string) ([]plex.Server, error)
	Sections(context.Context, plex.Server) ([]plex.Section, error)
	Page(context.Context, plex.Server, plex.Query) (plex.Page, error)
}
type choice struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Offline bool   `json:"offline"`
}
type view struct {
	Stale     bool `json:"stale,omitempty"`
	serverRef *plex.Server
	Server    string         `json:"server,omitempty"`
	Page      *plex.Page     `json:"page,omitempty"`
	Status    string         `json:"status"`
	Last      string         `json:"last,omitempty"`
	Servers   []choice       `json:"servers,omitempty"`
	Name      string         `json:"name,omitempty"`
	Sections  []plex.Section `json:"sections,omitempty"`
}

func browse(ctx context.Context, dir, action string, args []string) view {
	return browseWithStore(ctx, dir, action, args, nil)
}
func browseWithStore(ctx context.Context, dir, action string, args []string, db *store.Store) view {
	path := filepath.Join(dir, "session.json")
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return view{Status: "login"}
	}
	var s session
	if err != nil || json.Unmarshal(data, &s) != nil || s.ClientID == "" {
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
		s.Scope, err = randomID()
		if err != nil || save(path, s) != nil {
			return view{Status: "storage_error"}
		}
	}
	if action == "page" {
		if (len(args) != 5 && len(args) != 8 && len(args) != 9) || args[0] == "" || args[0] != s.LastServer {
			return view{Status: "invalid"}
		}
		start, e1 := strconv.Atoi(args[3])
		size, e2 := strconv.Atoi(args[4])
		q := plex.Query{Kind: args[1], Key: args[2], Start: start, Size: size}
		if len(args) >= 8 {
			q.Search, q.Sort, q.Filter = args[5], args[6], args[7]
		}
		if len(args) == 9 {
			q.Genre = args[8]
		}
		if e1 != nil || e2 != nil || !q.Valid() {
			return view{Status: "invalid"}
		}
		return openPageWithStore(ctx, plex.NewAPI(s.ClientID), s, args[0], q, db)
	}
	if action == "genres" {
		if len(args) != 5 || args[0] == "" || args[0] != s.LastServer {
			return view{Status: "invalid"}
		}
		key, e0 := strconv.ParseUint(args[2], 10, 63)
		start, e1 := strconv.Atoi(args[3])
		size, e2 := strconv.Atoi(args[4])
		if e0 != nil || key == 0 || e1 != nil || e2 != nil || start < 0 || start > 1<<31-1 || size < 1 || size > plex.PageSize || (args[1] != "movie" && args[1] != "show") {
			return view{Status: "invalid"}
		}
		return openGenres(ctx, plex.NewAPI(s.ClientID), s, args[0], args[2], start, size)
	}
	if action == "hub" {
		if (len(args) != 4 && len(args) != 5) || args[0] == "" || args[0] != s.LastServer {
			return view{Status: "invalid"}
		}
		search := ""
		if len(args) == 5 {
			search = args[4]
		}
		start, e1 := strconv.Atoi(args[2])
		size, e2 := strconv.Atoi(args[3])
		if e1 != nil || e2 != nil || start < 0 || start > 1<<31-1 || size < 1 || size > plex.PageSize || (args[1] != "continue" && args[1] != "recent" && args[1] != "search") {
			return view{Status: "invalid"}
		}
		return openHub(ctx, plex.NewAPI(s.ClientID), s, args[0], args[1], search, start, size)
	}
	if action == "collections" {
		if len(args) != 5 || args[0] == "" || args[0] != s.LastServer {
			return view{Status: "invalid"}
		}
		key, e0 := strconv.ParseUint(args[2], 10, 63)
		start, e1 := strconv.Atoi(args[3])
		size, e2 := strconv.Atoi(args[4])
		if e0 != nil || key == 0 || e1 != nil || e2 != nil || start < 0 || start > 1<<31-1 || size < 1 || size > plex.PageSize || (args[1] != "list" && args[1] != "items") {
			return view{Status: "invalid"}
		}
		return openCollections(ctx, plex.NewAPI(s.ClientID), s, args[0], args[1], args[2], start, size)
	}
	if action == "playlists" {
		if len(args) != 5 || args[0] == "" || args[0] != s.LastServer {
			return view{Status: "invalid"}
		}
		start, e1 := strconv.Atoi(args[3])
		size, e2 := strconv.Atoi(args[4])
		if e1 != nil || e2 != nil {
			return view{Status: "invalid"}
		}
		return openPlaylists(ctx, plex.NewAPI(s.ClientID), s, args[0], args[1], args[2], start, size)
	}
	requested := ""
	switch action {
	case "home":
		requested = s.LastServer
	case "servers":
	case "select":
		if len(args) == 1 {
			requested = args[0]
		}
	default:
		return view{Status: "invalid"}
	}
	return openServer(ctx, plex.NewAPI(s.ClientID), path, s, requested)
}

type genreLibrary interface {
	library
	Genres(context.Context, plex.Server, string, int, int) (plex.Page, error)
}

func openGenres(ctx context.Context, api genreLibrary, s session, id, section string, start, size int) view {
	key, err := strconv.ParseUint(section, 10, 63)
	if id == "" || id != s.LastServer || err != nil || key == 0 || start < 0 || start > 1<<31-1 || size < 1 || size > plex.PageSize {
		return view{Status: "invalid"}
	}
	return openServerRows(ctx, api, s, id, "genres", func(srv plex.Server) (plex.Page, error) {
		return api.Genres(ctx, srv, section, start, size)
	})
}

type playlistLibrary interface {
	library
	Playlists(context.Context, plex.Server, string, string, int, int) (plex.Page, error)
}

func openPlaylists(ctx context.Context, api playlistLibrary, s session, id, kind, key string, start, size int) view {
	parsed, err := strconv.ParseUint(key, 10, 63)
	validKey := (kind == "list" && key == "0") || (kind == "items" && err == nil && parsed > 0)
	if id == "" || id != s.LastServer || !validKey || start < 0 || start > 1<<31-1 || size < 1 || size > plex.PageSize {
		return view{Status: "invalid"}
	}
	return openServerRows(ctx, api, s, id, "playlists", func(srv plex.Server) (plex.Page, error) {
		return api.Playlists(ctx, srv, kind, key, start, size)
	})
}

type collectionLibrary interface {
	library
	Collections(context.Context, plex.Server, string, string, int, int) (plex.Page, error)
}

func openCollections(ctx context.Context, api collectionLibrary, s session, id, kind, key string, start, size int) view {
	parsed, err := strconv.ParseUint(key, 10, 63)
	if id == "" || id != s.LastServer || err != nil || parsed == 0 || (kind != "list" && kind != "items") || start < 0 || start > 1<<31-1 || size < 1 || size > plex.PageSize {
		return view{Status: "invalid"}
	}
	return openServerRows(ctx, api, s, id, "collections", func(srv plex.Server) (plex.Page, error) {
		return api.Collections(ctx, srv, kind, key, start, size)
	})
}

type hubLibrary interface {
	library
	Hub(context.Context, plex.Server, string, string, int, int) (plex.Page, error)
}

func openHub(ctx context.Context, api hubLibrary, s session, id, hub, search string, start, size int) view {
	if id == "" || id != s.LastServer || (hub != "continue" && hub != "recent" && hub != "search") || start < 0 || start > 1<<31-1 || size < 1 || size > plex.PageSize {
		return view{Status: "invalid"}
	}
	return openServerRows(ctx, api, s, id, "hub", func(srv plex.Server) (plex.Page, error) {
		return api.Hub(ctx, srv, hub, search, start, size)
	})
}

func openServerRows(ctx context.Context, api library, s session, id, status string, load func(plex.Server) (plex.Page, error)) view {
	servers, err := api.Servers(ctx, s.Token)
	if err == plex.ErrUnauthorized {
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
	if err == plex.ErrUnauthorized {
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
		if s.LastServer != id {
			s.LastServer = id
			if save(path, s) != nil {
				return view{Status: "storage_error"}
			}
		}
		return view{Status: "sections", Server: id, Name: srv.Name, Sections: sections}
	}
	return v
}

func openPage(ctx context.Context, api library, s session, id string, q plex.Query) view {
	return openPageWithStore(ctx, api, s, id, q, nil)
}
func openPageWithStore(ctx context.Context, api library, s session, id string, q plex.Query, db *store.Store) view {
	if id == "" || id != s.LastServer || !q.Valid() {
		return view{Status: "invalid"}
	}
	servers, err := api.Servers(ctx, s.Token)
	if err == plex.ErrUnauthorized {
		return view{Status: "reauth"}
	}
	if err != nil {
		return view{Status: "network_error"}
	}
	for _, srv := range servers {
		if srv.ClientIdentifier == id {
			if db != nil && s.Scope != "" && q.Search == "" && q.Sort == "" && q.Filter == "" && q.Genre == "" {
				l := store.List{Scope: s.Scope, Server: id, Kind: q.Kind, Key: q.Key}
				section, lookupErr := db.Section(ctx, l)
				if lookupErr == nil && section != "" {
					sections, checkErr := api.Sections(ctx, srv)
					if checkErr != nil {
						break
					}
					for _, available := range sections {
						allowedKind := (q.Kind == "movie" && available.Type == "movie") || (q.Kind != "movie" && available.Type == "show")
						if available.Key == section && allowedKind {
							if page, e := db.Page(ctx, l, q.Start, q.Size); e == nil {
								stale := false
								if source, ok := api.(interface {
									WatchStates(context.Context, plex.Server, []string) (map[string]plex.Item, error)
								}); ok && len(page.Items) > 0 {
									keys := make([]string, 0, len(page.Items))
									for _, item := range page.Items {
										keys = append(keys, item.RatingKey)
									}
									states, e := source.WatchStates(ctx, srv, keys)
									if e != nil {
										stale = true
									} else {
										for i := range page.Items {
											item := &page.Items[i]
											if state, found := states[item.RatingKey]; found {
												item.ViewOffset, item.ViewCount, item.LastViewedAt = state.ViewOffset, state.ViewCount, state.LastViewedAt
												if item.Type == "show" || item.Type == "season" {
													if state.LeafCount != nil {
														item.LeafCount = state.LeafCount
													}
													if state.ChildCount != nil {
														item.ChildCount = state.ChildCount
													}
													item.ViewedLeafCount = state.ViewedLeafCount
												}
											} else {
												stale = true
											}
										}
									}
								}
								return view{Status: "page", Server: id, Page: &page, serverRef: &srv, Stale: stale}
							}
						}
					}
					// A missing library indicates lost access. Do not expose its cache.
					break
				}
			}
			p, err := api.Page(ctx, srv, q)
			if err == nil {
				return view{Status: "page", Server: id, Page: &p, serverRef: &srv}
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
