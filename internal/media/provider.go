package media

import (
	"context"
	"io"
	"net/http"
)

// Catalogue defines read-only library browsing operations common to all media
// server backends (Plex, Emby, Jellyfin, etc.).
type Catalogue interface {
	Servers(ctx context.Context, accountToken string) ([]Server, error)
	Sections(ctx context.Context, s Server) ([]Section, error)
	Page(ctx context.Context, s Server, q Query) (Page, error)
	FirstCharacters(ctx context.Context, s Server, q Query) ([]JumpLetter, int, error)
	Related(ctx context.Context, s Server, key string, limit int) (Page, error)
	Genres(ctx context.Context, s Server, section string, start, size int) (Page, error)
	Hub(ctx context.Context, s Server, hub, search string, start, size int) (Page, error)
	Collections(ctx context.Context, s Server, kind, key string, start, size int) (Page, error)
	ItemDetails(ctx context.Context, s Server, key string) (Item, error)
	Avatar(ctx context.Context, s Server, accountToken string) (io.ReadCloser, error)
}

// Playback defines direct media streaming, artwork/subtitle proxying, and
// playback state synchronization operations.
type Playback interface {
	PlaybackDetails(ctx context.Context, s Server, key string) (PlaybackDetails, error)
	SelectPlayback(ctx context.Context, s Server, key, version string) (PlaybackDetails, string, []Subtitle, error)
	OpenPart(ctx context.Context, s Server, part, method, byteRange, userAgent string) (*http.Response, error)
	OpenSubtitle(ctx context.Context, s Server, subtitle, method string) (*http.Response, error)
	OpenImage(ctx context.Context, s Server, image, method string) (*http.Response, error)
	Timeline(ctx context.Context, s Server, key, state string, offset, duration int64) error
	MarkWatched(ctx context.Context, s Server, key string, watched bool) error
	SetRating(ctx context.Context, s Server, key string, rating int) error
	ValidImagePath(imagePath string) bool
	IsPosterPath(imagePath string) bool
}

// Provider is the full backend contract implemented by each media server
// adapter (e.g. internal/plex, future internal/emby).
type Provider interface {
	Kind() string
	CloseIdleConnections()
	Catalogue
	Playback
}

// FullPlaybackSource is an optional Provider capability returning both full
// item metadata (credits, ratings, ClearLogo) and playback streams/extras in a
// single server round-trip.
type FullPlaybackSource interface {
	FullPlaybackDetails(ctx context.Context, s Server, key string) (Item, PlaybackDetails, error)
}

// ChangeSource is an optional Provider capability for incremental delta sync.
type ChangeSource interface {
	Changes(ctx context.Context, s Server, section, kind string, since int64) ([]Change, error)
}

// BulkSource is an optional Provider capability for section-wide season/episode
// bulk pagination during initial library synchronization.
type BulkSource interface {
	BulkChildren(ctx context.Context, s Server, section, kind string, start, size int) (Page, error)
}

// CreditSource is an optional Provider capability for batched cast/crew backfill.
type CreditSource interface {
	Credits(ctx context.Context, s Server, keys []string) ([]Item, error)
}

// Watcher is an optional Provider capability for live library change events
// (e.g. WebSocket notifications).
type Watcher interface {
	Watch(ctx context.Context, s Server, connected func(), emit func(LibraryEvent)) error
}
