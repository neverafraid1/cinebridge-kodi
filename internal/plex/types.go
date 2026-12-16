package plex

import (
	"strings"

	"github.com/neverafraid1/cinebridge-kodi/internal/media"
)

const (
	PageSize    = media.PageSize
	ChangeLimit = media.ChangeLimit
	CreditBatch = media.CreditBatch
)

var (
	ErrUnauthorized = media.ErrUnauthorized
	ErrUnavailable  = media.ErrUnavailable
	ErrExpired      = media.ErrExpired
)

type (
	Connection      = media.Connection
	Server          = media.Server
	Section         = media.Section
	Query           = media.Query
	Rating          = media.Rating
	GUID            = media.GUID
	Tag             = media.Tag
	Artwork         = media.Artwork
	Person          = media.Person
	MediaInfo       = media.MediaInfo
	Item            = media.Item
	JumpLetter      = media.JumpLetter
	Page            = media.Page
	Stream          = media.Stream
	Version         = media.Version
	PlaybackDetails = media.PlaybackDetails
	Subtitle        = media.Subtitle
	Change          = media.Change
	LibraryEvent    = media.LibraryEvent
)

// Compile-time checks guaranteeing plex.API implements the full media.Provider
// contract and optional sync capabilities.
var (
	_ media.Provider     = API{}
	_ media.ChangeSource = API{}
	_ media.BulkSource   = API{}
	_ media.CreditSource = API{}
	_ media.Watcher      = API{}
)

// Kind identifies this backend adapter.
func (API) Kind() string { return media.ProviderPlex }

// ValidImagePath validates a Plex image path or metadata CDN URL.
func (API) ValidImagePath(p string) bool { return ValidImagePath(p) }

// IsPosterPath reports whether an image path is a prefetchable Plex poster.
func (API) IsPosterPath(p string) bool {
	return strings.HasPrefix(p, "/library/metadata/") && strings.Contains(p, "/thumb/")
}

// IsLogoPath reports whether an image path is a cacheable Plex ClearLogo.
func (API) IsLogoPath(p string) bool {
	return strings.Contains(p, "/clearLogo/")
}

// Extension returns a sanitized lowercase file extension from a part path.
func Extension(part string) string { return media.Extension(part) }
