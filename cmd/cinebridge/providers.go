package main

import (
	"fmt"

	"github.com/neverafraid1/cinebridge-kodi/internal/media"
	"github.com/neverafraid1/cinebridge-kodi/internal/plex"
)

// openProvider returns the media.Provider implementation for the given session.
// New backends (such as Emby or Jellyfin) only need to register here and
// implement media.Provider.
func openProvider(s session) (media.Provider, error) {
	switch s.providerKind() {
	case media.ProviderPlex:
		return plex.NewAPI(s.ClientID), nil
	default:
		return nil, fmt.Errorf("unsupported media provider: %s", s.Provider)
	}
}
