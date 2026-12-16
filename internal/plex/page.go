package plex

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/neverafraid1/cinebridge-kodi/internal/media"
)

func validKey(key string) bool {
	n, err := strconv.ParseUint(key, 10, 63)
	return err == nil && n > 0
}

func queryPath(q Query) string {
	if q.LocalGenre != "" || !validKey(q.Key) || q.Start < 0 || q.Start > 1<<31-1 || q.Size < 1 || q.Size > PageSize {
		return ""
	}
	if len(q.Search) > 300 || strings.ContainsAny(q.Search, "\r\n\x00") {
		return ""
	}
	switches := q.Search != "" || q.Sort != "" || q.Filter != "" || q.Genre != ""
	if switches && q.Kind != "movie" && q.Kind != "show" {
		return ""
	}
	values := url.Values{}
	if q.Search != "" {
		values.Set("title", q.Search)
	}
	if q.Genre != "" {
		if !validKey(q.Genre) {
			return ""
		}
		values.Set("genre", q.Genre)
	}
	switch q.Sort {
	case "":
	case "title", "year", "recent", "rating":
		values.Set("sort", map[string]string{"title": "titleSort:asc", "year": "year:desc", "recent": "addedAt:desc", "rating": "rating:desc"}[q.Sort])
	default:
		return ""
	}
	switch q.Filter {
	case "":
	case "unwatched":
		values.Set("unwatched", "1")
	case "watched":
		values.Set("unwatched", "0")
	case "progress":
		values.Set("inProgress", "1")
	case "uhd":
		values.Set("videoResolution", "4k")
	default:
		return ""
	}
	suffix := ""
	if len(values) > 0 {
		suffix = "?" + values.Encode()
	}
	switch q.Kind {
	case "movie", "show":
		return "/library/sections/" + q.Key + "/all" + suffix
	case "season", "episode":
		return "/library/metadata/" + q.Key + "/children"
	}
	return ""
}

// FirstCharacters returns A-Z jump offsets for an online Plex section.
func (a API) FirstCharacters(ctx context.Context, s Server, q Query) ([]JumpLetter, int, error) {
	if s.AccessToken == "" || s.ClientIdentifier == "" {
		return nil, 0, ErrUnauthorized
	}
	if !validKey(q.Key) || (q.Kind != "movie" && q.Kind != "show") {
		return nil, 0, ErrUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	values := url.Values{}
	if q.Search != "" {
		values.Set("title", q.Search)
	}
	if q.Genre != "" {
		if !validKey(q.Genre) {
			return nil, 0, ErrUnavailable
		}
		values.Set("genre", q.Genre)
	}
	switch q.Filter {
	case "unwatched":
		values.Set("unwatched", "1")
	case "watched":
		values.Set("unwatched", "0")
	case "progress":
		values.Set("inProgress", "1")
	case "uhd":
		values.Set("videoResolution", "4k")
	}
	suffix := ""
	if len(values) > 0 {
		suffix = "?" + values.Encode()
	}
	path := "/library/sections/" + q.Key + "/firstCharacter" + suffix
	type fcResp struct {
		MediaContainer *struct {
			Directory []struct {
				Key   string        `json:"key"`
				Title string        `json:"title"`
				Size  media.FlexInt `json:"size"`
			} `json:"Directory"`
		}
	}
	var v fcResp
	found := false
	for _, base := range a.orderedEndpoints(s) {
		if ctx.Err() != nil {
			break
		}
		if !a.identifyServer(ctx, base, s) {
			continue
		}
		var cand fcResp
		_, err := a.get(ctx, base+path, s.AccessToken, &cand, nil)
		if err == ErrUnauthorized || err == errNotFound {
			if err == ErrUnauthorized {
				a.verified.drop(s.ClientIdentifier, base)
			}
			return nil, 0, err
		}
		if err == nil && cand.MediaContainer != nil {
			v = cand
			found = true
			break
		}
		a.verified.drop(s.ClientIdentifier, base)
	}
	if !found {
		return nil, 0, ErrUnavailable
	}
	out := make([]JumpLetter, 0, len(v.MediaContainer.Directory))
	offset := 0
	for _, d := range v.MediaContainer.Directory {
		n := int(d.Size)
		if n <= 0 {
			continue
		}
		key := strings.ToUpper(strings.TrimSpace(d.Title))
		if len(key) != 1 || key[0] < 'A' || key[0] > 'Z' {
			key = "#"
		}
		if len(out) > 0 && out[len(out)-1].Key == key {
			out[len(out)-1].Count += n
		} else {
			out = append(out, JumpLetter{Key: key, Offset: offset, Count: n})
		}
		offset += n
	}
	return out, offset, nil
}

// Related returns Plex-suggested related movies or shows for a metadata key.
func (a API) Related(ctx context.Context, s Server, key string, limit int) (Page, error) {
	if s.AccessToken == "" || s.ClientIdentifier == "" {
		return Page{}, ErrUnauthorized
	}
	if !validKey(key) || limit < 1 || limit > PageSize {
		return Page{}, ErrUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	path := "/library/metadata/" + key + "/related?count=" + strconv.Itoa(limit)
	type relResp struct {
		MediaContainer *struct {
			Hub []struct {
				Metadata []Item `json:"Metadata"`
			} `json:"Hub"`
		}
	}
	var v relResp
	found := false
	for _, base := range a.orderedEndpoints(s) {
		if ctx.Err() != nil {
			break
		}
		if !a.identifyServer(ctx, base, s) {
			continue
		}
		var cand relResp
		_, err := a.get(ctx, base+path, s.AccessToken, &cand, nil)
		if err == ErrUnauthorized || err == errNotFound {
			if err == ErrUnauthorized {
				a.verified.drop(s.ClientIdentifier, base)
			}
			return Page{}, err
		}
		if err == nil && cand.MediaContainer != nil {
			v = cand
			found = true
			break
		}
		a.verified.drop(s.ClientIdentifier, base)
	}
	if !found {
		return Page{}, ErrUnavailable
	}
	seen := map[string]bool{key: true}
	items := make([]Item, 0, limit)
	for _, hub := range v.MediaContainer.Hub {
		for _, item := range hub.Metadata {
			if item.RatingKey == "" || seen[item.RatingKey] || (item.Type != "movie" && item.Type != "show") {
				continue
			}
			seen[item.RatingKey] = true
			items = append(items, item)
			if len(items) >= limit {
				return Page{Items: items, Size: limit}, nil
			}
		}
	}
	return Page{Items: items, Size: limit}, nil
}

// Genres returns a section's video genres as numeric IDs and display titles.
func (a API) Genres(ctx context.Context, s Server, section string, start, size int) (Page, error) {
	if !validKey(section) || start < 0 || start > 1<<31-1 || size < 1 || size > PageSize {
		return Page{}, ErrUnavailable
	}
	q := Query{Kind: "genre", Start: start, Size: size}
	c, headers, err := a.media(ctx, s, "/library/sections/"+section+"/genre", &q)
	if err != nil {
		return Page{}, err
	}
	if c.Directory == nil && (c.Size == nil || *c.Size != 0) {
		return Page{}, ErrUnavailable
	}
	c.Metadata = make([]Item, 0, len(c.Directory))
	for _, genre := range c.Directory {
		c.Metadata = append(c.Metadata, Item{RatingKey: genre.Key, Type: "genre", Title: genre.Title})
	}
	return c.page(q, headers)
}

func (a API) Page(ctx context.Context, s Server, q Query) (Page, error) {
	path := queryPath(q)
	if path == "" {
		return Page{}, ErrUnavailable
	}
	c, headers, err := a.media(ctx, s, path, &q)
	if err != nil {
		return Page{}, err
	}
	p, err := c.page(q, headers)
	if err != nil {
		return Page{}, ErrUnavailable
	}
	for _, item := range c.Metadata {
		if item.Type != q.Kind || !validKey(item.RatingKey) || item.Title == "" {
			return Page{}, ErrUnavailable
		}
	}
	return p, nil
}

// Hub returns server-wide video rows without trusting a path from the client.
func (a API) Hub(ctx context.Context, s Server, hub, search string, start, size int) (Page, error) {
	paths := map[string]string{"continue": "/hubs/continueWatching/items", "recent": "/library/recentlyAdded"}
	path := paths[hub]
	if hub == "search" && len(search) > 0 && len(search) <= 300 && strings.TrimSpace(search) != "" && !strings.ContainsAny(search, "\r\n\x00") {
		path = "/library/search?" + url.Values{"query": {search}}.Encode()
	} else if search != "" {
		return Page{}, ErrUnavailable
	}
	if path == "" || start < 0 || start > 1<<31-1 || size < 1 || size > PageSize {
		return Page{}, ErrUnavailable
	}
	q := Query{Kind: "mixed", Start: start, Size: size}
	c, headers, err := a.media(ctx, s, path, &q)
	if err == errNotFound && hub == "continue" && ctx.Err() == nil {
		// Older Plex servers expose the same video shelf as library/onDeck.
		c, headers, err = a.media(ctx, s, "/library/onDeck", &q)
	}
	if err != nil {
		return Page{}, err
	}
	if hub == "search" && c.SearchResult != nil {
		c.Metadata = make([]Item, len(c.SearchResult))
		for n, hit := range c.SearchResult {
			c.Metadata[n] = hit.Metadata
		}
	}
	return c.page(q, headers)
}

// Collections and their contents are selected only by numeric PMS identifiers.
func (a API) Collections(ctx context.Context, s Server, kind, key string, start, size int) (Page, error) {
	if !validKey(key) || start < 0 || start > 1<<31-1 || size < 1 || size > PageSize {
		return Page{}, ErrUnavailable
	}
	var path, rowKind string
	switch kind {
	case "list":
		path, rowKind = "/library/sections/"+key+"/collections", "collection"
	case "items":
		path, rowKind = "/library/collections/"+key+"/children", "mixed"
	default:
		return Page{}, ErrUnavailable
	}
	q := Query{Kind: rowKind, Start: start, Size: size}
	c, headers, err := a.media(ctx, s, path, &q)
	if err != nil {
		return Page{}, err
	}
	return c.page(q, headers)
}

// Playlists exposes video playlists and their video entries through fixed paths.
func (a API) Playlists(ctx context.Context, s Server, kind, key string, start, size int) (Page, error) {
	if start < 0 || start > 1<<31-1 || size < 1 || size > PageSize {
		return Page{}, ErrUnavailable
	}
	var path, rowKind string
	switch kind {
	case "list":
		if key != "0" {
			return Page{}, ErrUnavailable
		}
		path, rowKind = "/playlists?playlistType=video", "playlist"
	case "items":
		if !validKey(key) {
			return Page{}, ErrUnavailable
		}
		path, rowKind = "/playlists/"+key+"/items", "mixed"
	default:
		return Page{}, ErrUnavailable
	}
	q := Query{Kind: rowKind, Start: start, Size: size}
	c, headers, err := a.media(ctx, s, path, &q)
	if err != nil {
		return Page{}, err
	}
	return c.page(q, headers)
}

func (c *container) page(q Query, headers http.Header) (Page, error) {
	if c.Metadata == nil && (c.Size == nil || *c.Size != 0) {
		return Page{}, ErrUnavailable
	}
	offset, total := c.Offset, c.TotalSize
	for key, field := range map[string]**int{
		"X-Plex-Container-Start":      &offset,
		"X-Plex-Container-Total-Size": &total,
	} {
		if value := headers.Get(key); value != "" {
			n, err := strconv.ParseUint(value, 10, 31)
			if err != nil {
				return Page{}, ErrUnavailable
			}
			*field = new(int(n))
		}
	}
	rows := c.Metadata
	// Without a returned offset, total, or an entire list, we cannot tell
	// whether a server ignored a later-page request.
	if q.Start > 0 && offset == nil && total == nil && len(rows) > 0 && len(rows) <= q.Size {
		return Page{}, ErrUnavailable
	}
	if total != nil && (*total < 0 || len(rows) == 0 && q.Start < *total) {
		return Page{}, ErrUnavailable
	}
	// Some servers ignore pagination for children and return the entire list.
	if (offset == nil || *offset == 0) && (len(rows) > q.Size && total == nil || total != nil && *total == len(rows)) {
		total = new(len(rows))
		rows = rows[min(q.Start, len(rows)):min(q.Start+q.Size, len(rows))]
	} else if offset != nil && *offset != q.Start {
		return Page{}, ErrUnavailable
	} else if len(rows) > q.Size {
		rows = rows[:q.Size]
	}

	p := Page{Title: c.Title1, Start: q.Start, Size: q.Size, Total: total, Items: []Item{}}
	if p.Title == "" {
		p.Title = c.Title2
	}
	// Offsets count raw Plex rows, including any unsupported entries we skip.
	end := q.Start + len(rows)
	if len(rows) > 0 && (total != nil && end < *total || total == nil) {
		p.Next = end
		p.Size = len(rows) // Keep the server's smaller page size on subsequent requests.
	}
	for _, item := range rows {
		mixedVideo := q.Kind == "mixed" && (item.Type == "movie" || item.Type == "show" || item.Type == "season" || item.Type == "episode")
		allowed := item.Type == q.Kind || mixedVideo
		if q.Kind == "playlist" && item.PlaylistType != "video" {
			allowed = false
		}
		if allowed && validKey(item.RatingKey) && item.Title != "" {
			p.Items = append(p.Items, item)
		}
	}
	return p, nil
}

// BulkChildren obtains seasons or episodes from a single section with paging.
func (a API) BulkChildren(ctx context.Context, s Server, section, kind string, start, size int) (Page, error) {
	q := Query{Kind: kind, Key: section, Start: start, Size: size}
	if (kind != "season" && kind != "episode") || !q.Valid() {
		return Page{}, ErrUnavailable
	}
	typ := "3"
	if kind == "episode" {
		typ = "4"
	}
	c, h, err := a.media(ctx, s, "/library/sections/"+section+"/all?type="+typ+"&sort=index%3Aasc", &q)
	if err != nil {
		return Page{}, err
	}
	for _, item := range c.Metadata {
		if item.Type != kind || !validKey(item.RatingKey) || item.Title == "" || !validKey(item.ParentRatingKey) {
			return Page{}, ErrUnavailable
		}
	}
	return c.page(q, h)
}
