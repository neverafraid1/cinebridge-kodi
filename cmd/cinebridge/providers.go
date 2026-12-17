package main

import (
	"context"
	"fmt"
	"sync"

	"github.com/neverafraid1/cinebridge-kodi/internal/media"
	"github.com/neverafraid1/cinebridge-kodi/internal/plex"
)

type providerKey struct {
	kind      string
	clientID  string
	serverURL string
	userID    string
}

var (
	providerMu   sync.Mutex
	providerPool = map[providerKey]media.Provider{}
)

// openProvider returns a shared media.Provider implementation for the given
// session so HTTP connection pools and verified endpoint caches are reused
// across requests instead of recreated and leaked per call.
// New backends (such as Emby or Jellyfin) only need to register here and
// implement media.Provider.
func openProvider(s session) (media.Provider, error) {
	kind := s.providerKind()
	key := providerKey{
		kind:      kind,
		clientID:  s.ClientID,
		serverURL: s.ServerURL,
		userID:    s.UserID,
	}
	providerMu.Lock()
	defer providerMu.Unlock()
	if prov, ok := providerPool[key]; ok {
		return prov, nil
	}
	var prov media.Provider
	switch kind {
	case media.ProviderPlex:
		prov = plex.NewAPI(s.ClientID)
	default:
		return nil, fmt.Errorf("unsupported media provider: %s", s.Provider)
	}
	if len(providerPool) >= 8 {
		closeProvidersLocked()
	}
	providerPool[key] = prov
	return prov, nil
}

func linkProvider(ctx context.Context, kind, clientID string, notify func(code string, ttl int) error) (string, error) {
	switch kind {
	case "", media.ProviderPlex:
		return plex.Link(ctx, clientID, notify)
	default:
		return "", fmt.Errorf("unsupported media provider: %s", kind)
	}
}

func closeProvidersLocked() {
	for k, prov := range providerPool {
		prov.CloseIdleConnections()
		delete(providerPool, k)
	}
}

func resetProviders() {
	providerMu.Lock()
	defer providerMu.Unlock()
	closeProvidersLocked()
}
