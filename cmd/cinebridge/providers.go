package main

import (
	"fmt"
	"strings"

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

// validImagePath validates an artwork path against all registered providers.
func validImagePath(p string) bool {
	if p == "" || len(p) > 2048 || strings.Contains(p, "..") || strings.ContainsAny(p, "\r\n\x00") {
		return false
	}
	return plex.ValidImagePath(p)
}
