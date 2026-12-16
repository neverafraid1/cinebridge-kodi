package plex

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	plexapi "github.com/cplieger/plexapi/v3"
)

const PageSize = 50

// Kind describes the requested rows. Keys are local PMS section IDs or ratingKeys,
// never resource URLs or paths supplied by a skin or a Plex response.
type Query struct {
	Kind, Key            string
	Search, Sort, Filter string
	Genre                string
	FocusKey             string // Local initial selection, never sent to PMS.
	LocalGenre           string // SQLite label only. Never send this as a PMS genre ID.
	Start, Size          int
}

func validKey(key string) bool {
	n, err := strconv.ParseUint(key, 10, 63)
	return err == nil && n > 0
}

func (q Query) path() string {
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

func (q Query) Valid() bool {
	if q.LocalGenre != "" {
		if len(q.LocalGenre) > 300 || strings.ContainsAny(q.LocalGenre, "\r\n\x00") || q.Genre != "" || (q.Kind != "movie" && q.Kind != "show") {
			return false
		}
		q.LocalGenre = ""
	}
	return q.path() != ""
}

// This allowlist is also the format stored in SQLite and passed to Kodi.
// In particular it omits artwork URLs, media parts and file paths.
type Rating struct {
	Image string  `json:"image,omitempty"`
	Value float64 `json:"value,omitempty"`
	Type  string  `json:"type,omitempty"`
}
type GUID struct {
	ID string `json:"id"`
}
type Tag struct {
	Tag string `json:"tag"`
}
type Person struct {
	ID     plexapi.FlexInt64 `json:"id,omitempty"`
	TagKey string            `json:"tagKey,omitempty"`

	Tag   string `json:"tag"`
	Role  string `json:"role,omitempty"`
	Thumb string `json:"thumb,omitempty"`
}

// MediaInfo deliberately excludes Part, file paths, stream keys and tokens.
type MediaInfo struct {
	ID            plexapi.FlexInt64 `json:"id,omitempty"`
	DynamicRange  string            `json:"dynamicRange,omitempty"`
	DVProfile     plexapi.FlexInt   `json:"dvProfile,omitempty"`
	AudioProfile  string            `json:"audioProfile,omitempty"`
	Container     string            `json:"container,omitempty"`
	VideoCodec    string            `json:"videoCodec,omitempty"`
	AudioCodec    string            `json:"audioCodec,omitempty"`
	Width         plexapi.FlexInt   `json:"width,omitempty"`
	Height        plexapi.FlexInt   `json:"height,omitempty"`
	AudioChannels plexapi.FlexInt   `json:"audioChannels,omitempty"`
}

// Retain presentation facts without serializing Part, URLs or file names.
func (m *MediaInfo) UnmarshalJSON(data []byte) error {
	type plain MediaInfo
	var wire struct {
		*plain
		Part []rawPart
	}
	wire.plain = (*plain)(m)
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	m.readVideo(wire.Part)
	return nil
}
func (m *MediaInfo) readVideo(parts []rawPart) {
	for _, p := range parts {
		for _, v := range p.Stream {
			if v.StreamType != 1 {
				continue
			}
			label := strings.ToLower(v.DisplayTitle)
			switch {
			case v.DOVIPresent.Bool() || v.DOVIProfile > 0 || strings.Contains(label, "dovi") || strings.Contains(label, "dolby vision"):
				m.DynamicRange = "Dolby Vision"
				m.DVProfile = v.DOVIProfile
			case strings.Contains(label, "hdr10+"):
				m.DynamicRange = "HDR10+"
			case v.ColorTrc == "arib-std-b67" || strings.Contains(label, "hlg"):
				m.DynamicRange = "HLG"
			case strings.Contains(label, "hdr10"):
				m.DynamicRange = "HDR10"
			case v.ColorTrc == "smpte2084" || strings.Contains(label, "hdr"):
				m.DynamicRange = "HDR"
			}
			return
		}
	}
}

type Item struct {
	RatingImage           string           `json:"ratingImage,omitempty"`
	AudienceRatingImage   string           `json:"audienceRatingImage,omitempty"`
	FullCredits           bool             `json:"fullCredits,omitempty"`
	RatingKey             string           `json:"ratingKey"`
	Type                  string           `json:"type"`
	Title                 string           `json:"title"`
	PlaylistType          string           `json:"playlistType,omitempty"`
	Year                  int              `json:"year,omitempty"`
	AddedAt               int64            `json:"addedAt,omitempty"`
	UpdatedAt             int64            `json:"updatedAt,omitempty"`
	Summary               string           `json:"summary,omitempty"`
	Duration              int64            `json:"duration,omitempty"`
	Index                 *int             `json:"index,omitempty"`
	ParentIndex           *int             `json:"parentIndex,omitempty"`
	ParentRatingKey       string           `json:"parentRatingKey,omitempty"`
	GrandparentRatingKey  string           `json:"grandparentRatingKey,omitempty"`
	ParentTitle           string           `json:"parentTitle,omitempty"`
	GrandparentTitle      string           `json:"grandparentTitle,omitempty"`
	OriginalTitle         string           `json:"originalTitle,omitempty"`
	TitleSort             string           `json:"titleSort,omitempty"`
	Tagline               string           `json:"tagline,omitempty"`
	ContentRating         string           `json:"contentRating,omitempty"`
	Studio                string           `json:"studio,omitempty"`
	OriginallyAvailableAt string           `json:"originallyAvailableAt,omitempty"`
	Ratings               []Rating         `json:"Rating,omitempty"`
	Rating                float64          `json:"rating,omitempty"`
	AudienceRating        float64          `json:"audienceRating,omitempty"`
	UserRating            float64          `json:"userRating,omitempty"`
	ViewCount             int              `json:"viewCount,omitempty"`
	ViewOffset            int64            `json:"viewOffset,omitempty"`
	LastViewedAt          int64            `json:"lastViewedAt,omitempty"`
	LeafCount             *plexapi.FlexInt `json:"leafCount,omitempty"`
	ViewedLeafCount       *plexapi.FlexInt `json:"viewedLeafCount,omitempty"`
	ChildCount            *plexapi.FlexInt `json:"childCount,omitempty"`
	Thumb                 string           `json:"thumb,omitempty"`
	Composite             string           `json:"composite,omitempty"`
	Art                   string           `json:"art,omitempty"`
	ParentThumb           string           `json:"parentThumb,omitempty"`
	GrandparentThumb      string           `json:"grandparentThumb,omitempty"`
	ParentArt             string           `json:"parentArt,omitempty"`
	GrandparentArt        string           `json:"grandparentArt,omitempty"`
	GUID                  string           `json:"guid,omitempty"`
	GUIDs                 []GUID           `json:"Guid,omitempty"`
	Genre                 []Tag            `json:"Genre,omitempty"`
	Country               []Tag            `json:"Country,omitempty"`
	Director              []Person         `json:"Director,omitempty"`
	Writer                []Person         `json:"Writer,omitempty"`
	Producer              []Person         `json:"Producer,omitempty"`
	GuestStar             []Person         `json:"GuestStar,omitempty"`
	Role                  []Person         `json:"Role,omitempty"`
	Media                 []MediaInfo      `json:"Media,omitempty"`
}

type Page struct {
	FocusKey string `json:"focusKey,omitempty"`
	Title    string `json:"title,omitempty"`
	Items    []Item `json:"items"`
	Start    int    `json:"start"`
	Size     int    `json:"size"`
	Total    *int   `json:"total,omitempty"`
	Next     int    `json:"next,omitempty"`
}

func (a API) Page(ctx context.Context, s Server, q Query) (Page, error) {
	path := q.path()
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
