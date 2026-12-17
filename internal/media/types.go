package media

import (
	"encoding/json"
	"errors"
	"path"
	"regexp"
	"strconv"
	"strings"
)

const (
	ProviderPlex = "plex"
	ProviderEmby = "emby"

	PageSize    = 50
	ChangeLimit = 2000
	CreditBatch = 40
)

var (
	ErrUnauthorized = errors.New("not authorized")
	ErrUnavailable  = errors.New("unavailable")
	ErrUnsupported  = errors.New("unsupported media")
	ErrExpired      = errors.New("link code expired")
)

// ImageKind identifies the semantic role of an artwork path for cache routing.
type ImageKind uint8

const (
	ImageOther ImageKind = iota
	ImagePoster
	ImageLogo
	ImageBackdrop
	ImageCast
)

var (
	safeKeyPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)
	extPattern     = regexp.MustCompile(`^\.[a-z0-9]+$`)
)

// ValidKey checks that an item, section, or genre identifier is non-empty and
// safe for local storage and routing across providers (e.g. Plex numeric keys
// or Emby hex/UUID IDs), without path traversal or control characters.
func ValidKey(key string) bool {
	return safeKeyPattern.MatchString(key)
}

// Connection describes a reachable server endpoint.
type Connection struct {
	URI          string
	Local, Relay bool
}

// Server describes a media server managed by a Provider.
type Server struct {
	Provider                                      string `json:"provider,omitempty"`
	Name, ClientIdentifier, Provides, AccessToken string
	UserID                                        string `json:"userId,omitempty"`
	Presence                                      *bool
	HTTPSRequired                                 bool
	Connections                                   []Connection
}

// ProviderKind returns the normalized backend kind, defaulting to Plex for
// legacy saved sessions.
func (s Server) ProviderKind() string {
	if s.Provider == "" {
		return ProviderPlex
	}
	return s.Provider
}

// Section represents a movie or TV show library on a media server.
type Section struct {
	Key              string `json:"key"`
	Title            string `json:"title"`
	Type             string `json:"type"`
	Marker           string `json:"marker,omitempty"`
	UpdatedAt        int64  `json:"updatedAt,omitempty"`
	ScannedAt        int64  `json:"scannedAt,omitempty"`
	ContentChangedAt int64  `json:"contentChangedAt,omitempty"`
	Refreshing       bool   `json:"refreshing,omitempty"`
}

// Query describes a paged catalogue request. Keys are opaque server identifiers,
// never resource URLs or paths supplied by a skin.
type Query struct {
	Kind, Key            string
	Search, Sort, Filter string
	Genre                string
	FocusKey             string // Local initial selection, never sent upstream.
	LocalGenre           string // SQLite label only. Never send upstream as an ID.
	Start, Size          int
}

// Valid reports whether q satisfies provider-agnostic bounds and safety rules.
func (q Query) Valid() bool {
	if !ValidKey(q.Key) || q.Start < 0 || q.Start > 1<<31-1 || q.Size < 1 || q.Size > PageSize {
		return false
	}
	if len(q.Search) > 300 || strings.ContainsAny(q.Search, "\r\n\x00") {
		return false
	}
	if q.LocalGenre != "" {
		if len(q.LocalGenre) > 300 || strings.ContainsAny(q.LocalGenre, "\r\n\x00") || q.Genre != "" || (q.Kind != "movie" && q.Kind != "show") {
			return false
		}
	}
	switches := q.Search != "" || q.Sort != "" || q.Filter != "" || q.Genre != ""
	if switches && q.Kind != "movie" && q.Kind != "show" {
		return false
	}
	if q.Genre != "" && !ValidKey(q.Genre) {
		return false
	}
	switch q.Sort {
	case "", "title", "year", "recent", "rating":
	default:
		return false
	}
	switch q.Filter {
	case "", "unwatched", "watched", "progress", "uhd":
	default:
		return false
	}
	switch q.Kind {
	case "movie", "show", "season", "episode":
		return true
	default:
		return false
	}
}

type Rating struct {
	Image string  `json:"image,omitempty"`
	Value float64 `json:"value,omitempty"`
	Type  string  `json:"type,omitempty"`
}

type Tag struct {
	Tag string `json:"tag"`
}

type Artwork struct {
	Type string `json:"type,omitempty"`
	URL  string `json:"url,omitempty"`
}

type Person struct {
	ID     FlexInt64 `json:"id,omitempty"`
	TagKey string    `json:"tagKey,omitempty"`
	Tag    string    `json:"tag"`
	Role   string    `json:"role,omitempty"`
	Thumb  string    `json:"thumb,omitempty"`
}

// Identity returns a stable deduplication key for a person across libraries.
func (p Person) Identity() string {
	if p.TagKey != "" {
		return "key:" + p.TagKey
	}
	if p.ID > 0 {
		return "id:" + strconv.FormatInt(int64(p.ID), 10)
	}
	return "name:" + p.Tag
}

type rawMediaPart struct {
	Stream []Stream
}

// MediaInfo deliberately excludes Part, file paths, stream keys and tokens.
type MediaInfo struct {
	ID            FlexInt64 `json:"id,omitempty"`
	DynamicRange  string    `json:"dynamicRange,omitempty"`
	DVProfile     FlexInt   `json:"dvProfile,omitempty"`
	AudioProfile  string    `json:"audioProfile,omitempty"`
	Container     string    `json:"container,omitempty"`
	VideoCodec    string    `json:"videoCodec,omitempty"`
	AudioCodec    string    `json:"audioCodec,omitempty"`
	Width         FlexInt   `json:"width,omitempty"`
	Height        FlexInt   `json:"height,omitempty"`
	AudioChannels FlexInt   `json:"audioChannels,omitempty"`
}

// UnmarshalJSON retains presentation facts without serializing Part, URLs or file names.
func (m *MediaInfo) UnmarshalJSON(data []byte) error {
	type plain MediaInfo
	var wire struct {
		*plain
		Part []rawMediaPart
	}
	wire.plain = (*plain)(m)
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	m.ApplyStreams(wire.Part)
	return nil
}

// ApplyStreams extracts HDR / Dolby Vision hints from video streams.
func (m *MediaInfo) ApplyStreams(parts []rawMediaPart) {
	for _, p := range parts {
		if m.ApplyVideoStreams(p.Stream) {
			return
		}
	}
}

// ApplyVideoStreams inspects a stream slice and populates DynamicRange / DVProfile.
func (m *MediaInfo) ApplyVideoStreams(streams []Stream) bool {
	for _, v := range streams {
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
		return true
	}
	return false
}

// Item is the canonical catalogue item stored in SQLite and passed to Kodi.
type Item struct {
	RatingImage           string      `json:"ratingImage,omitempty"`
	AudienceRatingImage   string      `json:"audienceRatingImage,omitempty"`
	FullCredits           bool        `json:"fullCredits,omitempty"`
	RatingKey             string      `json:"ratingKey"`
	Type                  string      `json:"type"`
	Title                 string      `json:"title"`
	Year                  int         `json:"year,omitempty"`
	AddedAt               int64       `json:"addedAt,omitempty"`
	UpdatedAt             int64       `json:"updatedAt,omitempty"`
	Summary               string      `json:"summary,omitempty"`
	Duration              int64       `json:"duration,omitempty"`
	Index                 *int        `json:"index,omitempty"`
	ParentIndex           *int        `json:"parentIndex,omitempty"`
	ParentRatingKey       string      `json:"parentRatingKey,omitempty"`
	GrandparentRatingKey  string      `json:"grandparentRatingKey,omitempty"`
	ParentTitle           string      `json:"parentTitle,omitempty"`
	GrandparentTitle      string      `json:"grandparentTitle,omitempty"`
	OriginalTitle         string      `json:"originalTitle,omitempty"`
	TitleSort             string      `json:"titleSort,omitempty"`
	Tagline               string      `json:"tagline,omitempty"`
	ContentRating         string      `json:"contentRating,omitempty"`
	Studio                string      `json:"studio,omitempty"`
	OriginallyAvailableAt string      `json:"originallyAvailableAt,omitempty"`
	Ratings               []Rating    `json:"Rating,omitempty"`
	Rating                float64     `json:"rating,omitempty"`
	AudienceRating        float64     `json:"audienceRating,omitempty"`
	UserRating            float64     `json:"userRating,omitempty"`
	ViewCount             int         `json:"viewCount,omitempty"`
	ViewOffset            int64       `json:"viewOffset,omitempty"`
	Progress              int         `json:"progress,omitempty"`
	LastViewedAt          int64       `json:"lastViewedAt,omitempty"`
	LeafCount             *FlexInt    `json:"leafCount,omitempty"`
	ViewedLeafCount       *FlexInt    `json:"viewedLeafCount,omitempty"`
	Thumb                 string      `json:"thumb,omitempty"`
	ClearLogo             string      `json:"clearLogo,omitempty"`
	Art                   string      `json:"art,omitempty"`
	ParentThumb           string      `json:"parentThumb,omitempty"`
	GrandparentThumb      string      `json:"grandparentThumb,omitempty"`
	ParentArt             string      `json:"parentArt,omitempty"`
	GrandparentArt        string      `json:"grandparentArt,omitempty"`
	Genre                 []Tag       `json:"Genre,omitempty"`
	Collection            []Tag       `json:"Collection,omitempty"`
	Director              []Person    `json:"Director,omitempty"`
	Writer                []Person    `json:"Writer,omitempty"`
	Producer              []Person    `json:"Producer,omitempty"`
	GuestStar             []Person    `json:"GuestStar,omitempty"`
	Role                  []Person    `json:"Role,omitempty"`
	Media                 []MediaInfo `json:"Media,omitempty"`
}

func (i *Item) CreditGroups() [][]Person {
	return [][]Person{i.Role, i.GuestStar, i.Director, i.Writer, i.Producer}
}

// MergeCredits overlays enriched cast, crew, ratings, and media specs onto a
// cached catalogue item.
func (i *Item) MergeCredits(full *Item) {
	if full == nil {
		return
	}
	i.FullCredits = true
	i.Role = full.Role
	i.GuestStar = full.GuestStar
	i.Director = full.Director
	i.Writer = full.Writer
	i.Producer = full.Producer
	if len(full.Ratings) > 0 {
		i.Ratings = full.Ratings
	}
	if full.RatingImage != "" {
		i.RatingImage = full.RatingImage
	}
	if full.AudienceRatingImage != "" {
		i.AudienceRatingImage = full.AudienceRatingImage
	}
	if len(full.Media) > 0 {
		i.Media = full.Media
	}
}

func (item *Item) UnmarshalJSON(data []byte) error {
	type plain Item
	var wire struct {
		*plain
		Composite string    `json:"composite"`
		Image     []Artwork `json:"Image"`
	}
	wire.plain = (*plain)(item)
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	if item.Thumb == "" && wire.Composite != "" {
		item.Thumb = wire.Composite
	}
	if item.ClearLogo == "" {
		for _, img := range wire.Image {
			if strings.EqualFold(img.Type, "clearLogo") && isSafeClearLogoPath(img.URL) {
				item.ClearLogo = img.URL
				break
			}
		}
	}
	return nil
}

func isSafeClearLogoPath(p string) bool {
	if p == "" || len(p) > 2048 || strings.Contains(p, "..") || strings.ContainsAny(p, "\r\n\x00") {
		return false
	}
	return strings.HasPrefix(p, "/") || strings.HasPrefix(p, "https://")
}

type JumpLetter struct {
	Key    string `json:"key"`
	Offset int    `json:"offset"`
	Count  int    `json:"count"`
}

type Page struct {
	FocusKey   string       `json:"focusKey,omitempty"`
	Title      string       `json:"title,omitempty"`
	Items      []Item       `json:"items"`
	People     []Person     `json:"people,omitempty"`
	Letters    []JumpLetter `json:"letters,omitempty"`
	HasLetters bool         `json:"hasLetters,omitempty"`
	Start      int          `json:"start"`
	Size       int          `json:"size"`
	Total      *int         `json:"total,omitempty"`
	Next       int          `json:"next,omitempty"`
}

type Stream struct {
	DisplayTitle string   `json:"displayTitle,omitempty"`
	DOVIPresent  FlexBool `json:"DOVIPresent,omitempty"`
	DOVIProfile  FlexInt  `json:"DOVIProfile,omitempty"`
	ColorTrc     string   `json:"colorTrc,omitempty"`
	External     bool     `json:"external,omitempty"`
	ID           int64    `json:"id"`
	StreamType   int      `json:"streamType"`
	Codec        string   `json:"codec,omitempty"`
	Profile      string   `json:"profile,omitempty"`
	Language     string   `json:"language,omitempty"`
	LanguageCode string   `json:"languageCode,omitempty"`
	Title        string   `json:"title,omitempty"`
	Channels     int      `json:"channels,omitempty"`
	Selected     bool     `json:"selected,omitempty"`
	Forced       bool     `json:"forced,omitempty"`
	Key          string   `json:"key,omitempty"`
}

func (s *Stream) UnmarshalJSON(b []byte) error {
	type plain Stream
	var wire struct {
		*plain
		ID         FlexInt64 `json:"id"`
		StreamType FlexInt   `json:"streamType"`
		Channels   FlexInt   `json:"channels"`
		Selected   FlexBool  `json:"selected"`
		Forced     FlexBool  `json:"forced"`
	}
	wire.plain = (*plain)(s)
	if err := json.Unmarshal(b, &wire); err != nil {
		return err
	}
	s.ID = int64(wire.ID)
	s.StreamType = int(wire.StreamType)
	s.Channels = int(wire.Channels)
	s.Selected = wire.Selected.Bool()
	s.Forced = wire.Forced.Bool()
	return nil
}

type Marker struct {
	Type    string `json:"type"`
	StartMs int64  `json:"startMs"`
	EndMs   int64  `json:"endMs"`
}

type Extra struct {
	RatingKey string `json:"ratingKey"`
	Title     string `json:"title"`
	Subtype   string `json:"subtype,omitempty"`
}

type Version struct {
	ID            string   `json:"id"`
	Container     string   `json:"container,omitempty"`
	VideoCodec    string   `json:"videoCodec,omitempty"`
	AudioCodec    string   `json:"audioCodec,omitempty"`
	AudioProfile  string   `json:"audioProfile,omitempty"`
	AudioChannels FlexInt  `json:"audioChannels,omitempty"`
	DynamicRange  string   `json:"dynamicRange,omitempty"`
	DVProfile     FlexInt  `json:"dvProfile,omitempty"`
	Width         int      `json:"width,omitempty"`
	Height        int      `json:"height,omitempty"`
	Bitrate       int      `json:"bitrate,omitempty"`
	Streams       []Stream `json:"streams,omitempty"`
}

type PlaybackDetails struct {
	RatingKey            string    `json:"ratingKey"`
	ParentRatingKey      string    `json:"parentRatingKey,omitempty"`
	GrandparentRatingKey string    `json:"grandparentRatingKey,omitempty"`
	ParentIndex          *int      `json:"parentIndex,omitempty"`
	Index                *int      `json:"index,omitempty"`
	Type                 string    `json:"type"`
	Title                string    `json:"title"`
	ClearLogo            string    `json:"clearLogo,omitempty"`
	Duration             int64     `json:"duration"`
	ViewOffset           int64     `json:"viewOffset,omitempty"`
	ViewCount            int       `json:"viewCount,omitempty"`
	LastViewedAt         int64     `json:"lastViewedAt,omitempty"`
	Versions             []Version `json:"versions"`
	Markers              []Marker  `json:"markers,omitempty"`
	Extras               []Extra   `json:"extras,omitempty"`
}

type Subtitle struct {
	Path, Extension, Language string
	Forced                    bool
}

type Change struct {
	Kind, Key, Parent, Grandparent string
	UpdatedAt                      int64
}

// LibraryEvent is only a hint. Never trust notification paths or metadata.
type LibraryEvent struct {
	Section string
	Deleted bool
}

// Extension returns a sanitized lowercase file extension from a media part path.
func Extension(part string) string {
	clean, _, _ := strings.Cut(part, "?")
	clean, _, _ = strings.Cut(clean, "#")
	ext := strings.ToLower(path.Ext(clean))
	if len(ext) > 10 || !extPattern.MatchString(ext) {
		return ""
	}
	return ext
}
