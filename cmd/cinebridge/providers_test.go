package main

import (
	"testing"

	"github.com/neverafraid1/cinebridge-kodi/internal/media"
)

func TestOpenProvider(t *testing.T) {
	// Legacy sessions without an explicit Provider default to Plex.
	p, err := openProvider(session{ClientID: "client-1"})
	if err != nil || p == nil || p.Kind() != media.ProviderPlex {
		t.Fatalf("expected default plex provider, got (%v, %v)", p, err)
	}
	if _, ok := p.(media.Watcher); !ok {
		t.Fatal("expected plex provider to support media.Watcher")
	}
	if _, ok := p.(media.ChangeSource); !ok {
		t.Fatal("expected plex provider to support media.ChangeSource")
	}
	if _, ok := p.(media.BulkSource); !ok {
		t.Fatal("expected plex provider to support media.BulkSource")
	}
	if _, ok := p.(media.CreditSource); !ok {
		t.Fatal("expected plex provider to support media.CreditSource")
	}

	if _, err := openProvider(session{Provider: "unknown", ClientID: "client-1"}); err == nil {
		t.Fatal("expected error for unknown provider")
	}
}
